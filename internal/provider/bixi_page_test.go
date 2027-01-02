package provider

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// Only Acfufu's identifying bytes (#12205), not a challenge or cookie.
const bixiHTML = `<!DOCTYPE html><html><body><script src="https://bixi.alicdn.com/punish/verify.js"></script><script>var rgv587_flag = "deny";</script></body></html>`

const bixiQuotedTitle = "the upstream WAF returned a block or verification page; this candidate will not be retried for this request"

func TestBixiPageClassification(t *testing.T) {
	for _, tc := range []struct {
		name, ct, header, body string
		status                 int
		blocked                bool
	}{
		{"header", "text/html;charset=UTF-8", "1", "<html><body></body></html>", 200, true},
		{"header spaces", "text/html", " 1 ", "<html></html>", 200, true},
		{"body", "text/html", "", bixiHTML, 200, true},
		{"mislabeled html", "application/json", "", bixiHTML, 200, true},
		{"html as sse", "text/event-stream", "", bixiHTML, 200, true},
		{"protocol relative", "text/html", "", strings.ReplaceAll(bixiHTML, "https:", ""), 200, true},
		{"ordinary html", "text/html", "", "<html><title>Temporarily unavailable</title></html>", 200, false},
		{"header zero", "text/html", "0", "<html></html>", 200, false},
		{"header unknown", "text/html", "yes", "<html></html>", 200, false},
		{"url alone", "text/html", "", `<html>https://bixi.alicdn.com/punish/verify.js</html>`, 200, false},
		{"flag alone", "text/html", "", `<html>rgv587_flag</html>`, 200, false},
		{"lookalike host", "text/html", "", strings.ReplaceAll(bixiHTML, "bixi.alicdn.com/", "bixi.alicdn.com.example/"), 200, false},
		{"lookalike prefix", "text/html", "", strings.ReplaceAll(bixiHTML, "//bixi.alicdn.com/", "//not-bixi.alicdn.com/"), 200, false},
		{"other url query", "text/html", "", strings.ReplaceAll(bixiHTML, "https://bixi.", "https://docs.example/?next=https://bixi."), 200, false},
		{"other url path", "text/html", "", strings.ReplaceAll(bixiHTML, "https://bixi.", "https://docs.example/path//bixi."), 200, false},
		{"data src", "text/html", "", strings.ReplaceAll(bixiHTML, " src=", " data-src="), 200, false},
		{"flag mention", "text/html", "", strings.ReplaceAll(bixiHTML, `rgv587_flag = "deny"`, "rgv587_flag is described here"), 200, false},
		{"other flag", "text/html", "", strings.ReplaceAll(bixiHTML, "rgv587_flag", "not_rgv587_flag"), 200, false},
		{"quoted other attribute", "text/html", "", `<html><script data-note=" src='https://bixi.alicdn.com/punish/verify.js'" src="https://docs.example/example.js"></script><script>var rgv587_flag = "deny";</script></html>`, 200, false},
		{"mismatched quote", "text/html", "", strings.ReplaceAll(bixiHTML, "verify.js\"", "verify.js'"), 200, false},
		{"comparison", "text/html", "", strings.ReplaceAll(bixiHTML, "rgv587_flag =", "rgv587_flag =="), 200, false},
		{"strict comparison", "text/html", "", strings.ReplaceAll(bixiHTML, "rgv587_flag =", "rgv587_flag ==="), 200, false},
		{"arrow", "text/html", "", strings.ReplaceAll(bixiHTML, "rgv587_flag =", "rgv587_flag =>"), 200, false},
		{"commented script", "text/html", "", "<html><!--" + bixiHTML + "--></html>", 200, false},
		{"duplicate src", "text/html", "", strings.ReplaceAll(bixiHTML, "<script src=", `<script src="https://docs.example/example.js" src=`), 200, false},
		{"blocked title", "text/html", "1", `<html><title>You have been blocked</title></html>`, 200, true},
		{"json", "application/json", "1", `{"message":"https://bixi.alicdn.com/punish/ rgv587_flag"}`, 200, false},
		{"sse", "text/event-stream", "1", "data: {\"text\":\"rgv587_flag https://bixi.alicdn.com/punish/\"}\n\n", 200, false},
		{"empty", "application/json", "1", "", 200, false},
		{"invalid json", "application/json", "1", "upstream connect error", 200, false},
		{"not success", "text/html", "1", bixiHTML, 403, false},
		{"no content", "text/html", "1", "", 204, false},
		{"outside sample", "text/html", "", strings.Repeat(" ", 64<<10) + bixiHTML, 200, false},
		{"cut script", "text/html", "", `<html>var rgv587_flag = true;` + strings.Repeat(" ", (64<<10)-70) + `<script src="https://bixi.alicdn.com/punish/verify.js"></script></html>`, 200, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := http.Header{"Content-Type": {tc.ct}, "Content-Length": {"999"}, "X-Keep": {"kept"}}
			if tc.header != "" {
				h.Set("Bxpunish", tc.header)
			}
			res := &http.Response{StatusCode: tc.status, Status: "200 OK", Header: h, Body: io.NopCloser(strings.NewReader(tc.body))}
			got := NotAnAPIReply(res, "A: ")
			body, err := io.ReadAll(got.Body)
			got.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			noRetry := got.Header.Get("X-Should-Retry") == "false"
			if noRetry != tc.blocked || (tc.blocked && (got.StatusCode != 502 || !strings.Contains(string(body), "WAF") || strings.Contains(string(body), BlockedHint))) {
				t.Fatalf("blocked=%t want %t: %d %v %s", noRetry, tc.blocked, got.StatusCode, got.Header, body)
			}
			if tc.blocked {
				msg := APIError(body, got.Status)
				if !strings.Contains(msg, "WAF") || !ServedPage(msg) || strings.Contains(msg, BlockedHint) {
					t.Fatalf("classification lost after APIError: %s", msg)
				}
			}
			if got.Header.Get("X-Keep") != "kept" || h.Get("X-Should-Retry") != "" {
				t.Fatal("changed an unrelated or original header")
			}
		})
	}
}

// An incomplete sample is unknown; the dedicated header is independent
// evidence. Conversion still closes the original body just once.
func TestBixiPageFailedRead(t *testing.T) {
	for _, header := range []bool{false, true} {
		rd := &bixiFailedBody{Reader: strings.NewReader(bixiHTML)}
		h := http.Header{"Content-Type": {"text/html"}}
		if header {
			h.Set("Bxpunish", "1")
		}
		res := &http.Response{StatusCode: 200, Status: "200 OK", Header: h, Body: rd}
		got := NotAnAPIReply(res, "")
		b, err := io.ReadAll(got.Body)
		got.Body.Close()
		if err != nil || (got.Header.Get("X-Should-Retry") == "false") != header || rd.closed != 1 || got.ContentLength != int64(len(b)) {
			t.Fatalf("header=%t: %v %v closed=%d length=%d/%d", header, err, got.Header, rd.closed, got.ContentLength, len(b))
		}
	}
}

type bixiFailedBody struct {
	io.Reader
	closed int
}

func (b *bixiFailedBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

func (b *bixiFailedBody) Close() error { b.closed++; return nil }

// The model-test path also repairs a bare base with /v1. A recognized
// WAF page says nothing about a missing API, so it must not make that ask.
func TestBixiPageProbeKeepsBase(t *testing.T) {
	for _, proto := range []Protocol{Chat, Responses} {
		t.Run(string(proto), func(t *testing.T) {
			crsHome(t)
			var calls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body)
				calls.Add(1)
				w.Header().Set("Content-Type", "text/html")
				w.Header().Set("Bxpunish", "1")
				io.WriteString(w, bixiHTML)
			}))
			defer up.Close()
			p := Provider{ID: "a", Name: "A", Key: "k", Models: []string{"m"}, ListOff: true}
			if proto == Chat {
				p.Chat = up.URL
			} else {
				p.Responses = up.URL
			}
			if err := Save(p); err != nil {
				t.Fatal(err)
			}
			q, _ := Find("a")
			r := q.TestModels(context.Background(), []string{"m"})[0]
			if r.OK || r.Status != 502 || r.V1 != "" || calls.Load() != 1 {
				t.Fatalf("%+v after %d calls", r, calls.Load())
			}
			kept, _ := Find("a")
			if kept.Chat != p.Chat || kept.Responses != p.Responses {
				t.Fatalf("base moved: %+v", kept)
			}
		})
	}
}

func TestBixiPageDiscoveryKeepsBase(t *testing.T) {
	crsHome(t)
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		calls.Add(1)
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Bxpunish", "1")
		io.WriteString(w, bixiHTML)
	}))
	defer up.Close()
	p := Provider{Chat: up.URL, Responses: up.URL}
	if !p.servesAtBase(context.Background(), up.URL) || calls.Load() != 1 {
		t.Fatalf("a WAF refusal was read as a missing API, after %d calls", calls.Load())
	}
}

// A page's arbitrary title is not a classification marker. This ordinary
// website still gets the existing /v1 repair even if its title quotes it.
func TestBixiPageTitleIsNotAProbeMarker(t *testing.T) {
	crsHome(t)
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		calls.Add(1)
		if r.URL.Path == "/v1/chat/completions" {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"id":"c","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<html><title>"+bixiQuotedTitle+"</title></html>")
	}))
	defer up.Close()
	p := Provider{ID: "a", Name: "A", Key: "k", Chat: up.URL, Models: []string{"gpt-5.5"}, ListOff: true}
	if err := Save(p); err != nil {
		t.Fatal(err)
	}
	q, _ := Find("a")
	r := q.TestModels(context.Background(), []string{"gpt-5.5"})[0]
	if !r.OK || r.V1 != up.URL+"/v1" || calls.Load() != 2 {
		t.Fatalf("ordinary title skipped /v1: %+v after %d calls", r, calls.Load())
	}
}

func TestBixiPageProbeAtVersionRepair(t *testing.T) {
	for _, proto := range []Protocol{Chat, Responses} {
		t.Run(string(proto), func(t *testing.T) {
			crsHome(t)
			var roots, versions atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body)
				w.Header().Set("Content-Type", "text/html")
				if strings.HasPrefix(r.URL.Path, "/v1/") {
					versions.Add(1)
					w.Header().Set("Bxpunish", "1")
					io.WriteString(w, bixiHTML)
					return
				}
				roots.Add(1)
				io.WriteString(w, "<html><title>New API</title></html>")
			}))
			defer up.Close()
			p := Provider{ID: "a", Name: "A", Key: "k", Models: []string{"m"}, ListOff: true}
			if proto == Chat {
				p.Chat = up.URL
			} else {
				p.Responses = up.URL
			}
			if err := Save(p); err != nil {
				t.Fatal(err)
			}
			q, _ := Find("a")
			r := q.TestModels(context.Background(), []string{"m"})[0]
			kept, _ := Find("a")
			if r.OK || r.Status != 502 || r.V1 != "" || !strings.Contains(r.Error, "WAF") || roots.Load() != 1 || versions.Load() != 1 || kept.Base(proto) != up.URL {
				t.Fatalf("root=%d v1=%d base=%q %+v", roots.Load(), versions.Load(), kept.Base(proto), r)
			}
		})
	}
}
