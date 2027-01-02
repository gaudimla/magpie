package gateway

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/provider"
)

// The identifying bytes in Acfufu's #12205, with no challenge values.
// This is inert text served locally, never a page opened or a script run.
const bixiPage = `<!DOCTYPE html><html><body><script src="https://bixi.alicdn.com/punish/verify.js"></script><script>var rgv587_flag = "deny";</script></body></html>`

func bixiOn(t *testing.T, proto provider.Protocol, recover bool, calls *atomic.Int32) {
	t.Helper()
	bixiOnPage(t, proto, recover, calls, bixiPage)
}

func bixiOnPage(t *testing.T, proto provider.Protocol, recover bool, calls *atomic.Int32, page string) {
	t.Helper()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		var req struct{ Stream bool }
		if err != nil || json.Unmarshal(data, &req) != nil {
			t.Error("unreadable request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if calls.Add(1) > 1 && recover {
			x := goodReply(proto, req.Stream)
			w.Header().Set("Content-Type", x.ctype)
			io.WriteString(w, x.body)
			return
		}
		w.Header().Set("Content-Type", "text/html;charset=UTF-8")
		w.Header().Set("Bxpunish", "1")
		io.WriteString(w, page)
	}))
	t.Cleanup(up.Close)
	p := provider.Provider{ID: "a", Name: "A", Key: "k", Models: []string{"m"}}
	switch proto {
	case provider.Responses:
		p.Responses = up.URL + "/v1"
	case provider.Anthropic:
		p.Anthropic = up.URL
	default:
		p.Chat = up.URL + "/v1"
	}
	if err := provider.Save(p); err != nil {
		t.Fatal(err)
	}
}

// The arbitrary title of a WAF page must not replace its classification
// with an account/IP diagnosis when the generated error is read again.
func TestBixiPageTitles(t *testing.T) {
	for _, title := range []string{"You have been blocked", "quota exceeded", "verify your account"} {
		t.Run(title, func(t *testing.T) {
			fresh(t)
			fastPauses(t)
			var calls atomic.Int32
			bixiOnPage(t, provider.Chat, false, &calls, "<html><title>"+title+"</title></html>")
			s := New()
			rec := askOn(s, provider.Chat, "a/m", false)
			tries := s.trace.routes[len(s.trace.routes)-1].Tries
			if rec.Code != 502 || calls.Load() != 1 || rec.Header().Get("X-Should-Retry") != "false" || !strings.Contains(rec.Body.String(), "WAF") || strings.Contains(rec.Body.String(), provider.BlockedHint) || len(tries) != 1 || tries[0].Fail != failOther || tries[0].Rest != nil {
				t.Fatalf("%d calls=%d %v %s tries=%+v", rec.Code, calls.Load(), rec.Header(), rec.Body.String(), tries)
			}
		})
	}
}

// The only candidate must not consume the in-place and patience budgets
// on a recognized WAF page, on any API or client stream setting. A new
// request can still reach the same candidate if the block has cleared.
func TestBixiPageNoRetry(t *testing.T) {
	for _, proto := range []provider.Protocol{provider.Chat, provider.Responses, provider.Anthropic} {
		for _, stream := range []bool{false, true} {
			for _, recover := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/stream=%t/recover=%t", proto, stream, recover), func(t *testing.T) {
					fresh(t)
					fastPauses(t)
					var calls atomic.Int32
					bixiOn(t, proto, recover, &calls)
					s := New()
					start := time.Now()
					rec := askOn(s, proto, "a/m", stream)
					t.Logf("http=%d answer=%t calls=%d elapsed=%s", rec.Code, strings.Contains(rec.Body.String(), "from b"), calls.Load(), time.Since(start))
					if rec.Code != http.StatusBadGateway || calls.Load() != 1 {
						t.Fatalf("want one failed attempt, got %d after %d calls: %s", rec.Code, calls.Load(), rec.Body.String())
					}
					if rec.Header().Get("X-Should-Retry") != "false" || !strings.Contains(rec.Body.String(), "WAF") || strings.Contains(rec.Body.String(), "<html") {
						t.Fatalf("missing no-retry WAF error: %v %s", rec.Header(), rec.Body.String())
					}
					tries := s.trace.routes[len(s.trace.routes)-1].Tries
					if len(tries) != 1 || tries[0].Rest != nil || tries[0].Fail != failOther || s.resting("a") {
						t.Fatalf("want one ordinary failure without an account rest: %+v", tries)
					}
					if recover {
						next := askOn(s, proto, "a/m", false)
						if next.Code != 200 || !strings.Contains(next.Body.String(), "from b") || calls.Load() != 2 {
							t.Fatalf("next request: %d after %d calls: %s", next.Code, calls.Load(), next.Body.String())
						}
					}
				})
			}
		}
	}
}

// B's temporary failure still has its own retries and patience rounds;
// A's WAF page is excluded from both, not the entire group.
func TestBixiPageOtherCandidateRetries(t *testing.T) {
	for _, proto := range []provider.Protocol{provider.Chat, provider.Responses, provider.Anthropic} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", proto, stream), func(t *testing.T) {
				fresh(t)
				fastPauses(t)
				var calls atomic.Int32
				bixiOn(t, proto, false, &calls)
				busy := reply{503, "application/json", `{"error":{"message":"upstream connect error"}}`}
				b := &scripted{replies: []reply{busy, busy, busy, goodReply(proto, stream)}}
				notAPIOn(t, "b", proto, b)
				if err := provider.SaveGroup(provider.Group{Name: "G", Members: []string{"a/m", "b/m"}, Routing: provider.Ordered}); err != nil {
					t.Fatal(err)
				}
				rec := askOn(New(), proto, "group/g", stream)
				if rec.Code != 200 || !strings.Contains(rec.Body.String(), "from b") || calls.Load() != 1 || b.n != 4 || rec.Header().Get("X-Should-Retry") == "false" {
					t.Fatalf("%d A=%d B=%d %v %s", rec.Code, calls.Load(), b.n, rec.Header(), rec.Body.String())
				}
			})
		}
	}
}

// A WAF page is not evidence of a base missing /v1. That repair is also
// a second upstream request, and must obey the recognized no-retry page.
func TestBixiPageNoVersionRetry(t *testing.T) {
	for _, proto := range []provider.Protocol{provider.Chat, provider.Responses} {
		t.Run(string(proto), func(t *testing.T) {
			fresh(t)
			fastPauses(t)
			var calls atomic.Int32
			bixiOn(t, proto, false, &calls)
			p, err := provider.Find("a")
			if err != nil {
				t.Fatal(err)
			}
			p.Chat = strings.TrimSuffix(p.Chat, "/v1")
			p.Responses = strings.TrimSuffix(p.Responses, "/v1")
			if err := provider.Save(*p); err != nil {
				t.Fatal(err)
			}
			rec := askOn(New(), proto, "a/m", false)
			if rec.Code != 502 || calls.Load() != 1 {
				t.Fatalf("%d after %d calls: %s", rec.Code, calls.Load(), rec.Body.String())
			}
			kept, _ := provider.Find("a")
			if kept.Chat != p.Chat || kept.Responses != p.Responses {
				t.Fatalf("WAF page moved the base: %+v", kept)
			}
		})
	}
}

// A remote magpie's structured WAF error keeps the directive through the
// next gateway. A subsequent healthy request has no stale directive.
func TestBixiPageThroughRemote(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			fresh(t)
			fastPauses(t)
			var vendorCalls, remoteCalls atomic.Int32
			bixiOn(t, provider.Chat, true, &vendorCalls)
			h := New().Handler()
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "POST" && r.URL.Path == "/v1/chat/completions" {
					remoteCalls.Add(1)
				}
				h.ServeHTTP(w, r)
			}))
			defer remote.Close()
			if err := provider.Save(provider.Provider{ID: "office", Name: "Office", Key: "k", Preset: provider.RemoteMagpiePreset, Chat: remote.URL + "/v1", Models: []string{"a/m"}}); err != nil {
				t.Fatal(err)
			}
			s := New()
			rec := askOn(s, provider.Chat, "office/a/m", stream)
			if rec.Code != 502 || rec.Header().Get("X-Should-Retry") != "false" || !strings.Contains(rec.Body.String(), "WAF") || vendorCalls.Load() != 1 || remoteCalls.Load() != 1 {
				t.Fatalf("%d vendor=%d remote=%d %v %s", rec.Code, vendorCalls.Load(), remoteCalls.Load(), rec.Header(), rec.Body.String())
			}
			next := askOn(s, provider.Chat, "office/a/m", false)
			if next.Code != 200 || next.Header().Get("X-Should-Retry") == "false" || !strings.Contains(next.Body.String(), "from b") || vendorCalls.Load() != 2 || remoteCalls.Load() != 2 {
				t.Fatalf("next: %d vendor=%d remote=%d %v %s", next.Code, vendorCalls.Load(), remoteCalls.Load(), next.Header(), next.Body.String())
			}
		})
	}
}

// The first page may be the relay's site; a WAF on the /v1 repair must
// replace it, not be discarded and allow both paths to be retried.
func TestBixiPageAtVersionRepair(t *testing.T) {
	for _, proto := range []provider.Protocol{provider.Chat, provider.Responses} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", proto, stream), func(t *testing.T) {
				fresh(t)
				fastPauses(t)
				var roots, versions atomic.Int32
				var recovered atomic.Bool
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					data, _ := io.ReadAll(r.Body)
					var req struct{ Stream bool }
					if err := json.Unmarshal(data, &req); err != nil {
						t.Error(err)
						w.WriteHeader(400)
						return
					}
					if strings.HasPrefix(r.URL.Path, "/v1/") {
						versions.Add(1)
						if recovered.Load() {
							x := goodReply(proto, req.Stream)
							w.Header().Set("Content-Type", x.ctype)
							io.WriteString(w, x.body)
							return
						}
						w.Header().Set("Bxpunish", "1")
						w.Header().Set("Content-Type", "text/html")
						io.WriteString(w, bixiPage)
						return
					}
					roots.Add(1)
					w.Header().Set("Content-Type", "text/html")
					io.WriteString(w, "<html><title>New API</title></html>")
				}))
				defer up.Close()
				p := provider.Provider{ID: "a", Name: "A", Key: "k", Models: []string{"m"}}
				if proto == provider.Chat {
					p.Chat = up.URL
				} else {
					p.Responses = up.URL
				}
				if err := provider.Save(p); err != nil {
					t.Fatal(err)
				}
				s := New()
				rec := askOn(s, proto, "a/m", stream)
				kept, _ := provider.Find("a")
				if rec.Code != 502 || roots.Load() != 1 || versions.Load() != 1 || rec.Header().Get("X-Should-Retry") != "false" || !strings.Contains(rec.Body.String(), "WAF") || kept.Base(proto) != up.URL {
					t.Fatalf("%d root=%d v1=%d base=%q %v %s", rec.Code, roots.Load(), versions.Load(), kept.Base(proto), rec.Header(), rec.Body.String())
				}
				recovered.Store(true)
				for i := 0; i < 2; i++ {
					next := askOn(s, proto, "a/m", false)
					kept, _ = provider.Find("a")
					if next.Code != 200 || !strings.Contains(next.Body.String(), "from b") || next.Header().Get("X-Should-Retry") == "false" || roots.Load() != 2 || versions.Load() != int32(2+i) || kept.Base(proto) != up.URL+"/v1" {
						t.Fatalf("next %d: %d root=%d v1=%d base=%q %s", i, next.Code, roots.Load(), versions.Load(), kept.Base(proto), next.Body.String())
					}
				}
			})
		}
	}
}
