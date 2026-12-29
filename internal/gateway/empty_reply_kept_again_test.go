package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/provider"
)

// emptyAnthropicStream is an Anthropic Messages stream that ends cleanly
// with nothing said: no text, no tool call, no reasoning.
var emptyAnthropicStream = sse(
	"event: message_start\ndata: "+`{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","content":[],"usage":{"input_tokens":50000,"output_tokens":0}}}`,
	"event: message_delta\ndata: "+`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":0}}`,
	"event: message_stop\ndata: "+`{"type":"message_stop"}`)

// emptyThenAnswer is an Anthropic Messages upstream that can answer its next
// few requests with emptyAnthropicStream, then as cacheWriter does.
type emptyThenAnswer struct {
	cacheWriter
	mu      sync.Mutex
	empties int
	asked   int
}

func (e *emptyThenAnswer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	e.asked++
	empty := e.empties > 0
	if empty {
		e.empties--
	}
	e.mu.Unlock()
	if !empty {
		e.cacheWriter.ServeHTTP(w, r)
		return
	}
	io.ReadAll(r.Body)
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	io.WriteString(w, emptyAnthropicStream)
}

func (e *emptyThenAnswer) arm(empties int) {
	e.mu.Lock()
	e.empties, e.asked = empties, 0
	e.mu.Unlock()
}

func (e *emptyThenAnswer) askedTimes() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.asked
}

// A conversation kept on a member for its warm cache whose member answers
// with an empty 200 stream is asked again in place once before the request
// moves to another member (#11837): moving at once sends the whole
// conversation uncached to the next member. A second empty reply falls back
// as before, without resting the member.
func TestKeptConversationEmptyReplyAskedAgainBeforeItMoves(t *testing.T) {
	const (
		first = `{"model":"group/g","messages":[{"role":"user","content":"hi"}]}`
		again = `{"model":"group/g","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"yo"},{"role":"user","content":"more"}]}`
	)
	for _, c := range []struct {
		name    string
		empties int
		want    string
		aAsked  int
		bAsked  int
		tries   int
	}{
		{"empty once, retried in place", 1, "a", 2, 0, 2},
		{"empty twice, then next member", 2, "b", 2, 1, 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			fresh(t)
			pause := retryPause
			retryPause = time.Millisecond
			t.Cleanup(func() { retryPause = pause })
			a := &emptyThenAnswer{cacheWriter: cacheWriter{wrote: 3000}}
			b := &emptyThenAnswer{cacheWriter: cacheWriter{wrote: 3000}}
			au, bu := httptest.NewServer(a), httptest.NewServer(b)
			t.Cleanup(au.Close)
			t.Cleanup(bu.Close)
			for _, p := range []provider.Provider{
				{ID: "pa", Name: "A", Key: "a-key", Models: []string{"m"}, Anthropic: au.URL + "/v1"},
				{ID: "pb", Name: "B", Key: "b-key", Models: []string{"m"}, Anthropic: bu.URL + "/v1"},
			} {
				if err := provider.Save(p); err != nil {
					t.Fatal(err)
				}
			}
			if err := provider.SaveGroup(provider.Group{ID: "g", Name: "G", Members: []string{"pa/m", "pb/m"}, Routing: provider.Pace, Affinity: provider.AffinitySession}); err != nil {
				t.Fatal(err)
			}
			s := New()
			if code, body := postAs(t, s, "s1", first); code != 200 || !strings.Contains(body, "from a-key") {
				t.Fatalf("first turn %d %s, want a's answer", code, body)
			}
			a.arm(c.empties)
			code, got := postAs(t, s, "s1", again)
			if code != 200 || !strings.Contains(got, "from "+c.want+"-key") {
				t.Fatalf("next request %d %s, want %s's answer", code, got, c.want)
			}
			if n := a.askedTimes(); n != c.aAsked {
				t.Fatalf("a asked %d times, want %d", n, c.aAsked)
			}
			if n := b.askedTimes(); n != c.bAsked {
				t.Fatalf("b asked %d times, want %d", n, c.bAsked)
			}
			r := lastRoute(s)
			if len(r.Tries) != c.tries {
				t.Fatalf("tries %+v, want %d", r.Tries, c.tries)
			}
			if f := r.Tries[0]; f.Rest != nil || !strings.Contains(f.Error, emptyReply) || !f.Kept {
				t.Fatalf("first try %+v, want kept empty reply without rest", f)
			}
			if c.want == "a" && r.Tries[0].Status != 502 {
				t.Fatalf("first try status %d, want 502", r.Tries[0].Status)
			}
		})
	}
}
