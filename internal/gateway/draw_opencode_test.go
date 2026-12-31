package gateway

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
	"github.com/yetone/magpie/internal/provider"
)

// OpenCode Console serves these models on different APIs under the same
// host. Its OpenAI images endpoint rejects the other protocols (#12042).
func TestOpenCodeConsoleImageRoutes(t *testing.T) {
	fresh(t)
	const root = "https://opencode.ai/inference"
	for _, c := range []struct{ base, model, path string }{
		{root, "gemini-nano-banana-2.1", "/google/v1beta/models/gemini-nano-banana-2.1:generateContent"},
		{root, "seedream-5.5", "/openrouter/api/v1/images"},
		{"https://relay.example/inference", "seedream-5.5", "/openai/v1/images/generations"},
		{root, "gpt-image-2", "/openai/v1/images/generations"},
	} {
		t.Run(c.model, func(t *testing.T) {
			p := provider.Provider{ID: "zen", Name: "Console", Chat: c.base + "/openai/v1", Gemini: c.base + "/google/v1beta", Key: "test", Models: []string{c.model}}
			s := New()
			s.client = &http.Client{Transport: countTransport(func(r *http.Request) (*http.Response, error) {
				b, _ := io.ReadAll(r.Body)
				if r.Method != "POST" || r.URL.String() != c.base+c.path {
					t.Errorf("sent %s %s, want POST %s", r.Method, r.URL, c.base+c.path)
					return &http.Response{StatusCode: 400, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"type":"ModelProtocolUnsupported","message":"Model does not support this protocol."}}`))}, nil
				}
				if r.Header.Get("Authorization") != "Bearer test" {
					t.Error("missing Console bearer key")
				}
				reply := `{"data":[{"b64_json":"` + base64.StdEncoding.EncodeToString(pngBytes) + `"}]}`
				q := gjson.ParseBytes(b)
				switch {
				case c.model == "gemini-nano-banana-2.1":
					if !q.Get(`generationConfig.responseModalities.#(=="IMAGE")`).Exists() || !strings.HasPrefix(q.Get("contents.0.parts.0.text").String(), "a magpie") {
						t.Errorf("generateContent body %s", b)
					}
					reply = vertexDrawn()
				case c.model == "seedream-5.5" && c.base == root:
					if q.Get("size").Exists() || q.Get("aspect_ratio").String() != "16:9" || q.Get("resolution").String() != "2K" || q.Get("model").String() != c.model {
						t.Errorf("images body %s", b)
					}
				}
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(reply))}, nil
			})}
			out, code, err := s.drawAsked(context.Background(), p, c.model, drawing{Prompt: "a magpie", N: 1, Size: "2048x1152"})
			if err != nil || code != 200 || len(out.Images) != 1 {
				t.Fatalf("%d %v", code, err)
			}
		})
	}
}
