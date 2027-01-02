package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/provider"
)

// MiniMax Code's session reached the gateway but not Fireworks' router
// (#12139). Keep the actual preset addresses: only the transport is fake.
func TestFireworksSessionAffinity(t *testing.T) {
	fresh(t)
	const base = "https://api.fireworks.ai/inference"
	const model = "accounts/fireworks/routers/deepseek-v4p1-flash-1214-ultrafast"
	const header = "X-Session-Affinity"
	const messages = `{"model":"fw/` + model + `","max_tokens":32,"messages":[{"role":"user","content":"hello"}]}`
	const chat = `{"model":"fw/` + model + `","messages":[{"role":"user","content":"hi"}]}`
	const responses = `{"model":"fw/` + model + `","input":"hi"}`
	p := provider.Provider{ID: "fw", Name: "Fireworks Nexus", Preset: "fireworks-nexus", Key: "k", Models: []string{model}, Chat: base + "/v1", Responses: base + "/v1", Anthropic: base}
	save := func() {
		t.Helper()
		if err := provider.Save(p); err != nil {
			t.Fatal(err)
		}
	}
	save()
	ask := func(path, body, session, affinity string) string {
		t.Helper()
		s := New()
		var sent http.Header
		var url string
		s.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			sent, url = r.Header.Clone(), r.URL.String()
			w := httptest.NewRecorder()
			(&fastUp{}).ServeHTTP(w, r)
			return w.Result(), nil
		})
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("User-Agent", "minimax-code")
		if path == "/v1/messages" {
			r.Header.Set("Anthropic-Version", "2023-06-01")
		}
		if session != "" {
			r.Header.Set("X-Mavis-Session-Id", session)
		}
		if affinity != "" {
			r.Header.Set(header, affinity)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		want := base + path
		if path == "/v1/messages" {
			want = p.Anthropic + path
		}
		if w.Code != 200 || url != want {
			t.Fatalf("%s: got %d from %s, want 200 from %s: %s", path, w.Code, url, want, w.Body.String())
		}
		if sent.Get("X-Mavis-Session-Id") != "" {
			t.Fatal("agent session header forwarded")
		}
		var values []string
		for k, v := range sent {
			if strings.EqualFold(k, header) {
				values = append(values, v...)
			}
		}
		if len(values) > 1 {
			t.Fatal("more than one affinity header")
		}
		return strings.Join(values, "")
	}
	const id = "mvs_private_first"
	a := ask("/v1/messages", messages, id, "")
	b := ask("/v1/messages", strings.Replace(messages, "hello", "next turn", 1), id, "")
	c := ask("/v1/messages", messages, "mvs_private_second", "")
	if a == "" || a != b || c == "" || a == c || strings.Contains(a, "mvs_private") {
		t.Errorf("want a stable opaque affinity for each session, got %q, %q and %q", a, b, c)
	}
	for path, body := range map[string]string{"/v1/chat/completions": chat, "/v1/responses": responses} {
		if got := ask(path, body, id, ""); got == "" || got != a {
			t.Errorf("%s affinity %q, want %q", path, got, a)
		}
	}
	if ask("/v1/messages", messages, "", "") != "" {
		t.Error("invented a session")
	}
	if ask("/v1/messages", messages, id, "client") != "client" {
		t.Error("lost the caller's affinity")
	}
	for _, field := range []string{"user", "prompt_cache_key"} {
		if ask("/v1/chat/completions", `{"`+field+`":"own",`+chat[1:], id, "") != "" {
			t.Errorf("competing with %s in the body", field)
		}
	}
	p.Headers = map[string]string{"x-session-affinity": "configured"}
	save()
	if ask("/v1/messages", messages, id, "client") != "configured" {
		t.Error("provider header didn't win")
	}
	p.Headers = nil
	p.Anthropic = "https://relay.example/inference"
	save()
	if ask("/v1/messages", messages, id, "client") != "" {
		t.Error("sent Fireworks affinity to a relay")
	}
}

// A token count or a similar host isn't a turn at Fireworks. A beta
// query on a Messages request still is.
func TestFireworksAffinityTarget(t *testing.T) {
	const base = "https://api.fireworks.ai/inference/v1/messages"
	for _, target := range []string{base + "/count_tokens", "https://api.fireworks.ai.example/inference/v1/messages", "http://api.fireworks.ai/inference/v1/messages"} {
		r := httptest.NewRequest("POST", target, nil)
		if fireworksAffinity(&provider.Provider{}, r, nil, nil, "session") != "" {
			t.Errorf("sent affinity to %s", target)
		}
	}
	r := httptest.NewRequest("POST", base+"?beta=true", nil)
	if fireworksAffinity(&provider.Provider{}, r, nil, nil, "session") == "" {
		t.Error("no affinity with a beta query")
	}
}
