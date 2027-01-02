package gateway

import (
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/provider"
)

// Real pauses for #12205. Run alongside TestRemoteRetryCost with
// MAGPIE_RETRY_COST=1, before and after a retry change. The ordinary suite
// uses the fast regression tests. Counts are where the upstream receives
// each request, including failed requests, not the gateway's trace alone.
func TestBixiRetryCost(t *testing.T) {
	if os.Getenv("MAGPIE_RETRY_COST") == "" {
		t.Skip("MAGPIE_RETRY_COST=1 measures real retry waits")
	}
	old := retryPause
	retryPause = time.Second
	t.Cleanup(func() { retryPause = old })
	for _, stream := range []bool{false, true} {
		for _, mode := range []string{"persistent", "recover", "group recover", "group persistent"} {
			t.Run(fmt.Sprintf("%s/stream=%t", mode, stream), func(t *testing.T) {
				fresh(t)
				var a atomic.Int32
				bixiOn(t, provider.Chat, mode == "recover", &a)
				model := "a/m"
				busy := reply{503, "application/json", `{"error":{"message":"upstream connect error"}}`}
				b := &scripted{replies: []reply{busy}}
				if strings.HasPrefix(mode, "group") {
					if mode == "group recover" {
						b.replies = append(b.replies, goodReply(provider.Chat, stream))
					}
					notAPIOn(t, "b", provider.Chat, b)
					if err := provider.SaveGroup(provider.Group{Name: "G", Members: []string{"a/m", "b/m"}, Routing: provider.Ordered}); err != nil {
						t.Fatal(err)
					}
					model = "group/g"
				}
				start := time.Now()
				rec := askOn(New(), provider.Chat, model, stream)
				answer := strings.Contains(rec.Body.String(), "from b")
				t.Logf("http=%d answer=%t A=%d B=%d elapsed=%s", rec.Code, answer, a.Load(), b.n, time.Since(start))
				if a.Load() != 1 {
					t.Errorf("WAF candidate asked %d times, want 1", a.Load())
				}
				if mode == "group recover" {
					if rec.Code != 200 || !answer || b.n != 2 {
						t.Errorf("want B's answer after two asks: %d %s", rec.Code, rec.Body.String())
					}
				} else if answer || rec.Code < 400 && !(stream && strings.Contains(rec.Body.String(), "error")) {
					t.Errorf("want structured failure, got %d %s", rec.Code, rec.Body.String())
				}
			})
		}
	}
}
