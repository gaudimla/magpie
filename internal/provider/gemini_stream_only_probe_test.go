package provider

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Regression test for #11023: a key provider with StreamOnly enabled must
// probe Gemini models via :streamGenerateContent?alt=sse, not the
// non-streaming :generateContent endpoint.
func TestProviderTestGeminiHonorsStreamOnly(t *testing.T) {
	sandboxHome(t)
	var mu sync.Mutex
	var whole, stream int
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		mu.Lock()
		switch {
		case strings.HasSuffix(r.URL.Path, ":generateContent"):
			whole++
		case strings.HasSuffix(r.URL.Path, ":streamGenerateContent"):
			stream++
		}
		mu.Unlock()
		if strings.HasSuffix(r.URL.Path, ":generateContent") {
			rw.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(rw, `{"error":{"message":"请求被拒绝"}}`)
			return
		}
		if !strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
			http.NotFound(rw, r)
			return
		}
		rw.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(rw, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"gem-ok\"}]},\"finishReason\":\"STOP\"}]}\n\n")
	}))
	t.Cleanup(srv.Close)

	p := Provider{
		ID:         "relay",
		Name:       "Relay",
		Gemini:     srv.URL + "/v1beta",
		Key:        "sk-relay",
		Models:     []string{"gemini-3-flash"},
		StreamOnly: true,
	}
	rs := p.TestModels(context.Background(), []string{"gemini-3-flash"})
	if len(rs) != 1 || !rs[0].OK || rs[0].Protocol != Gemini {
		t.Fatalf("results %+v, want one OK Gemini result", rs)
	}
	mu.Lock()
	w, s := whole, stream
	mu.Unlock()
	if w != 0 || s != 1 {
		t.Fatalf("upstream calls whole=%d stream=%d, want whole=0 stream=1", w, s)
	}
}

// A Gemini SSE response is read after its 200: an in-stream error fails the
// probe, and a normal candidates chunk is accepted as the answer.
func TestProviderTestGeminiStreamErrorAfter200(t *testing.T) {
	sandboxHome(t)
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ":generateContent") {
			rw.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(rw, `{"error":{"message":"请求被拒绝"}}`)
			return
		}
		if !strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
			http.NotFound(rw, r)
			return
		}
		rw.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(rw, "data: {\"error\":{\"message\":\"quota gone\"}}\n\n")
	}))
	t.Cleanup(srv.Close)

	p := Provider{
		ID:         "relay",
		Name:       "Relay",
		Gemini:     srv.URL + "/v1beta",
		Key:        "sk-relay",
		Models:     []string{"gemini-3-flash"},
		StreamOnly: true,
	}
	rs := p.TestModels(context.Background(), []string{"gemini-3-flash"})
	if len(rs) != 1 || rs[0].OK || !strings.Contains(rs[0].Error, "quota gone") {
		t.Fatalf("results %+v, want failed result with in-stream error", rs)
	}
}
