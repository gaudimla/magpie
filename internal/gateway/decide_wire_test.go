package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/yetone/magpie/internal/provider"
)

// A decision model listed under a user id (`magpie model id`) or given an
// upstream wire name (`magpie model wire`) is asked for by that upstream id
// on /v1/systemone, in a decision group's members, in a routing group's
// classifier, and in AskSystemOne (#11853).
func TestSystemOneSendsModelIDAndWireUpstream(t *testing.T) {
	const ask = `{"model":%q,"state":{"message":"hi"},"questions":{"intent":{"type":"choice","criteria":{"bug":null,"chat":null}}}}`

	newDecideServer := func(t *testing.T) (*httptest.Server, func() []string) {
		t.Helper()
		var mu sync.Mutex
		var got []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/systemone" {
				http.NotFound(w, r)
				return
			}
			var q struct{ Model string }
			json.NewDecoder(r.Body).Decode(&q)
			mu.Lock()
			got = append(got, q.Model)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{
				"model": q.Model,
				"answers": map[string]any{
					"ok":     map[string]any{"type": "noul", "noul": 1},
					"levels": map[string]any{"type": "noul", "noul": 0},
					"intent": map[string]any{"type": "choice", "choice": "bug", "confidence": 0.9},
				},
				"usage": map[string]int{"input_tokens": 10, "output_tokens": 2},
			})
		}))
		t.Cleanup(srv.Close)
		return srv, func() []string {
			mu.Lock()
			defer mu.Unlock()
			out := slices.Clone(got)
			got = nil
			return out
		}
	}

	t.Run("model id", func(t *testing.T) {
		fresh(t)
		srv, asked := newDecideServer(t)
		if err := provider.Save(provider.Provider{
			ID:     "volc",
			Name:   "Volc",
			Key:    "k",
			Chat:   srv.URL + "/v1",
			Decide: srv.URL + "/v1",
			Models: []string{"ep-20261229-abc"},
		}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := provider.SetModelID("volc/ep-20261229-abc", "doubao-lite-systemone"); err != nil {
			t.Fatal(err)
		}
		if err := provider.SetModelAPI("volc/doubao-lite-systemone", "decide"); err != nil {
			t.Fatal(err)
		}
		if err := provider.SaveGroup(provider.Group{
			ID:      "dg",
			Name:    "DG",
			Members: []string{"volc/doubao-lite-systemone"},
		}); err != nil {
			t.Fatal(err)
		}

		s := New()
		// 1. Direct /v1/systemone
		code, out := sendTo(s, "/v1/systemone", strings.Replace(ask, "%q", `"volc/doubao-lite-systemone"`, 1))
		if code != 200 || !strings.Contains(out, `"choice":"bug"`) {
			t.Fatalf("/v1/systemone: %d %s", code, out)
		}
		if got := asked(); !slices.Equal(got, []string{"ep-20261229-abc"}) {
			t.Fatalf("/v1/systemone sent models %v, want [ep-20261229-abc]", got)
		}

		// 2. Decision group member
		code, out = sendTo(s, "/v1/systemone", strings.Replace(ask, "%q", `"group/dg"`, 1))
		if code != 200 || !strings.Contains(out, `"choice":"bug"`) {
			t.Fatalf("decision group: %d %s", code, out)
		}
		if got := asked(); !slices.Equal(got, []string{"ep-20261229-abc"}) {
			t.Fatalf("decision group sent models %v, want [ep-20261229-abc]", got)
		}

		// 3. Routing group classifier
		if v, err := s.askClassifier("volc/doubao-lite-systemone", []string{"chat", "bug"}, before{}, false, "fix this"); err != nil || v.Intent != "bug" {
			t.Fatalf("classifier: %+v %v", v, err)
		}
		if got := asked(); len(got) == 0 || slices.ContainsFunc(got, func(m string) bool { return m != "ep-20261229-abc" }) {
			t.Fatalf("classifier sent models %v, want only ep-20261229-abc", got)
		}

		// 4. AskSystemOne probe (e.g. model test / detect)
		p, err := provider.Find("volc")
		if err != nil {
			t.Fatal(err)
		}
		if err := p.AskSystemOne(context.Background(), "doubao-lite-systemone"); err != nil {
			t.Fatalf("AskSystemOne: %v", err)
		}
		if got := asked(); !slices.Equal(got, []string{"ep-20261229-abc"}) {
			t.Fatalf("AskSystemOne sent models %v, want [ep-20261229-abc]", got)
		}
	})

	t.Run("model wire", func(t *testing.T) {
		fresh(t)
		srv, asked := newDecideServer(t)
		if err := provider.Save(provider.Provider{
			ID:     "volc",
			Name:   "Volc",
			Key:    "k",
			Chat:   srv.URL + "/v1",
			Decide: srv.URL + "/v1",
			Models: []string{"doubao-lite-systemone"},
		}); err != nil {
			t.Fatal(err)
		}
		if err := provider.SetModelAPI("volc/doubao-lite-systemone", "decide"); err != nil {
			t.Fatal(err)
		}
		if err := provider.SetUpstreamName("volc/doubao-lite-systemone", "ep-wire-999"); err != nil {
			t.Fatal(err)
		}
		s := New()
		code, out := sendTo(s, "/v1/systemone", strings.Replace(ask, "%q", `"volc/doubao-lite-systemone"`, 1))
		if code != 200 || !strings.Contains(out, `"choice":"bug"`) {
			t.Fatalf("/v1/systemone: %d %s", code, out)
		}
		if got := asked(); !slices.Equal(got, []string{"ep-wire-999"}) {
			t.Fatalf("/v1/systemone sent models %v, want [ep-wire-999]", got)
		}

		p, err := provider.Find("volc")
		if err != nil {
			t.Fatal(err)
		}
		if err := p.AskSystemOne(context.Background(), "doubao-lite-systemone"); err != nil {
			t.Fatalf("AskSystemOne: %v", err)
		}
		if got := asked(); !slices.Equal(got, []string{"ep-wire-999"}) {
			t.Fatalf("AskSystemOne sent models %v, want [ep-wire-999]", got)
		}
	})

	t.Run("model id overridden by explicit wire", func(t *testing.T) {
		fresh(t)
		srv, asked := newDecideServer(t)
		if err := provider.Save(provider.Provider{
			ID:     "volc",
			Name:   "Volc",
			Key:    "k",
			Chat:   srv.URL + "/v1",
			Decide: srv.URL + "/v1",
			Models: []string{"ep-own-1"},
		}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := provider.SetModelID("volc/ep-own-1", "doubao-lite-systemone"); err != nil {
			t.Fatal(err)
		}
		if err := provider.SetModelAPI("volc/doubao-lite-systemone", "decide"); err != nil {
			t.Fatal(err)
		}
		if err := provider.SetUpstreamName("volc/doubao-lite-systemone", "ep-override-2"); err != nil {
			t.Fatal(err)
		}
		s := New()
		code, out := sendTo(s, "/v1/systemone", strings.Replace(ask, "%q", `"volc/doubao-lite-systemone"`, 1))
		if code != 200 || !strings.Contains(out, `"choice":"bug"`) {
			t.Fatalf("/v1/systemone: %d %s", code, out)
		}
		if got := asked(); !slices.Equal(got, []string{"ep-override-2"}) {
			t.Fatalf("/v1/systemone sent models %v, want [ep-override-2]", got)
		}
	})

	t.Run("provider wildcard wire with model id", func(t *testing.T) {
		fresh(t)
		srv, asked := newDecideServer(t)
		if err := provider.Save(provider.Provider{
			ID:     "volc",
			Name:   "Volc",
			Key:    "k",
			Chat:   srv.URL + "/v1",
			Decide: srv.URL + "/v1",
			Models: []string{"ep-own-1"},
		}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := provider.SetModelID("volc/ep-own-1", "doubao-lite-systemone"); err != nil {
			t.Fatal(err)
		}
		if err := provider.SetModelAPI("volc/doubao-lite-systemone", "decide"); err != nil {
			t.Fatal(err)
		}
		if err := provider.SetUpstreamName("volc/*", "vendor/*"); err != nil {
			t.Fatal(err)
		}
		s := New()
		code, out := sendTo(s, "/v1/systemone", strings.Replace(ask, "%q", `"volc/doubao-lite-systemone"`, 1))
		if code != 200 || !strings.Contains(out, `"choice":"bug"`) {
			t.Fatalf("/v1/systemone: %d %s", code, out)
		}
		if got := asked(); !slices.Equal(got, []string{"vendor/ep-own-1"}) {
			t.Fatalf("/v1/systemone sent models %v, want [vendor/ep-own-1]", got)
		}
	})

	t.Run("sent name header variables reflect upstream id", func(t *testing.T) {
		fresh(t)
		var gotHeader string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotHeader = r.Header.Get("X-Model-Name")
			io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"model":"vendor/ep-own-1","answers":{"intent":{"type":"choice","choice":"bug","confidence":0.9}}}`)
		}))
		t.Cleanup(srv.Close)
		if err := provider.Save(provider.Provider{
			ID:      "volc",
			Name:    "Volc",
			Key:     "k",
			Chat:    srv.URL + "/v1",
			Decide:  srv.URL + "/v1",
			Models:  []string{"vendor/ep-own-1"},
			Headers: map[string]string{"X-Model-Name": "${modelName}"},
		}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := provider.SetModelID("volc/vendor/ep-own-1", "doubao-lite-systemone"); err != nil {
			t.Fatal(err)
		}
		if err := provider.SetModelAPI("volc/doubao-lite-systemone", "decide"); err != nil {
			t.Fatal(err)
		}
		s := New()
		code, out := sendTo(s, "/v1/systemone", strings.Replace(ask, "%q", `"volc/doubao-lite-systemone"`, 1))
		if code != 200 || !strings.Contains(out, `"choice":"bug"`) {
			t.Fatalf("/v1/systemone: %d %s", code, out)
		}
		if gotHeader != "ep-own-1" {
			t.Fatalf("X-Model-Name = %q, want ep-own-1", gotHeader)
		}
	})
}
