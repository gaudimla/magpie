package gateway

import (
	"net/http"
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/provider"
)

// minimaxSensitiveBody is MiniMax's 422 content safety refusal as reported
// in #11855 / #9556: input new_sensitive with trailing code (1026).
const minimaxSensitiveBody = `{"type":"error","error":{"type":"unprocessable_entity_error","message":"input new_sensitive, messages[214]'s content[1] image is sensitive, please check your input (1026)","http_code":"422"}}`

// MiniMax's 1026/1027 content safety refusal in a 422 is a policy refusal
// (#11855): the group asks its next member, marks the try failRefused, and
// does not rest the refusing member.
func TestMiniMaxSensitiveRefusalFailsOver(t *testing.T) {
	for _, routing := range []string{provider.Ordered, provider.Fastest} {
		for _, ask := range []struct{ name, body string }{
			{"whole", `{"model":"group/g","messages":[{"role":"user","content":"hi"}]}`},
			{"stream", `{"model":"group/g","stream":true,"messages":[{"role":"user","content":"hi"}]}`},
		} {
			t.Run(routing+"/"+ask.name, func(t *testing.T) {
				fresh(t)
				a := &scripted{replies: []reply{{422, "", minimaxSensitiveBody}}}
				b := &scripted{replies: []reply{{200, "", chatOK}}}
				scriptedOn(t, "a", provider.Chat, a)
				scriptedOn(t, "b", provider.Chat, b)
				if err := provider.SaveGroup(provider.Group{Name: "G", Members: []string{"a/m", "b/m"}, Routing: routing}); err != nil {
					t.Fatal(err)
				}
				s := New()
				code, body := sendTo(s, "/v1/chat/completions", ask.body)
				if code != 200 || !strings.Contains(body, "hello") || strings.Contains(body, "new_sensitive") || b.n != 1 {
					t.Fatalf("%d %s (a %d, b %d)", code, body, a.n, b.n)
				}
				if a.n == 0 {
					return
				}
				r := lastRoute(s)
				if len(r.Tries) != 2 || r.Tries[0].Fail != failRefused || r.Tries[0].Rest != nil || r.Status != 200 {
					t.Fatalf("tries: %+v", r.Tries)
				}
				if s.resting("a") {
					t.Fatal("a MiniMax 1026 refusal rested the member")
				}
			})
		}
	}
}

// Recognized from MiniMax's 1026/1027 error code (error.code, trailing
// "(1026)"/"(1027)" in the error message, or base_resp.status_code) paired
// with its sensitive/safety wording; unrelated 1026 errors, quoted words,
// and ordinary replies are not refusals.
func TestMiniMaxSensitiveRefusalIsAPolicyRefusal(t *testing.T) {
	for _, c := range []struct {
		name, body string
		refused    bool
	}{
		{"422 new_sensitive (1026)", minimaxSensitiveBody, true},
		{"as magpie keeps it (HTTP 422 suffix)", `{"type":"error","error":{"type":"unprocessable_entity_error","message":"蚂蚁数科 DTMaaS: input new_sensitive, messages[214]'s content[1] image is sensitive, please check your input (1026) (HTTP 422, unprocessable_entity_error)","http_code":"422"}}`, true},
		{"provider-prefixed message (1026)", `{"error":{"type":"unprocessable_entity_error","message":"蚂蚁数科 DTMaaS: input new_sensitive, messages[214]'s content[1] image is sensitive, please check your input (1026)"}}`, true},
		{"video sensitive (1026)", `{"type":"error","error":{"type":"unprocessable_entity_error","message":"video description contains sensitive content (1026)","http_code":"422"}}`, true},
		{"base_resp 1026", `{"base_resp":{"status_code":1026,"status_msg":"input new_sensitive"}}`, true},
		{"numeric code 1026", `{"error":{"code":1026,"message":"input new_sensitive"}}`, true},
		{"string code 1027 content safety", `{"error":{"code":"1027","message":"output image failed content safety check"}}`, true},
		{"trailing (1027) output new_sensitive", `{"error":{"message":"output new_sensitive (1027)"}}`, true},
		{"Chinese sensitive with 1026", `{"error":{"code":"1026","message":"输入内容敏感"}}`, true},
		{"unrelated code 1026", `{"error":{"code":1026,"message":"invalid temperature parameter"}}`, false},
		{"trailing (1026) unrelated", `{"error":{"message":"insufficient balance (1026)"}}`, false},
		{"quoted sensitive with 1026", `{"error":{"code":1026,"message":"invalid stop sequence \"input new_sensitive\""}}`, false},
		{"quoted (1026) not at end", `{"error":{"code":"invalid_request_error","message":"bad text \"input new_sensitive (1026)\" in prompt"}}`, false},
		{"base_resp 1008 balance", `{"base_resp":{"status_code":1008,"status_msg":"insufficient balance"}}`, false},
		{"plain 422 validation", `{"error":{"type":"unprocessable_entity_error","message":"messages[0].content is required"}}`, false},
		{"answer quoting it", `{"choices":[{"message":{"role":"assistant","content":"input new_sensitive, image is sensitive (1026)"}}]}`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			note, ok := policyRefusal([]byte(c.body))
			if ok != c.refused {
				t.Fatalf("policyRefusal = %v (%q), want %v", ok, note, c.refused)
			}
			if ok && !strings.Contains(note, "sensitive") {
				t.Fatalf("note %q, want sensitive", note)
			}
		})
	}
}

// In a stream error frame, MiniMax's 1026 refusal is recognized as a
// policy refusal too.
func TestMiniMaxSensitiveRefusalInStreamFrame(t *testing.T) {
	kind, status, msg := streamEvent([]byte("data: " + minimaxSensitiveBody))
	if kind != eventRefusalError || status != refusedStatus || !strings.Contains(msg, "sensitive") {
		t.Fatalf("streamEvent = %d, %d, %q", kind, status, msg)
	}
}

// Any route that rests a candidate after a failure leaves it be for
// MiniMax's 1026 refusal.
func TestMiniMaxSensitiveRefusalRestsNobody(t *testing.T) {
	fresh(t)
	s := &Server{}
	p := provider.Provider{ID: "dtmaas", Name: "DTMaaS", Chat: "https://example.com/v1", Key: "k"}
	c := candidate{p: p, model: "minimax-m3.1-flash", rest: p.ID}
	if r := s.restAfter(&c, 422, http.Header{}, []byte(minimaxSensitiveBody)); r.Why != failRefused || r.By != "off" {
		t.Errorf("rests as %s by %s, want %s by off", r.Why, r.By, failRefused)
	}
}
