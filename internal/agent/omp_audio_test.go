package agent

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/provider"
	"gopkg.in/yaml.v3"
)

// omp checks its model's inputs before sending audio. A list of just text
// and image kept even Astra's WAV out of the request (#12191).
func TestOmpAudioInput(t *testing.T) {
	home := syncHome(t)
	version := "19.9.1"
	was, described := ompVersion, provider.Described
	ompVersion = func() string { return version }
	provider.Described = func() bool { return false }
	t.Cleanup(func() { ompVersion, provider.Described = was, described })
	p := provider.Provider{ID: "resp", Name: "Resp", Key: "k", Responses: "http://127.0.0.1:1/v1", Models: []string{"gpt-6.3-astra", "gpt-5.5", "ear"}}
	if err := provider.Save(p); err != nil {
		t.Fatal(err)
	}
	no := false
	if err := catalog.SaveLive(p.ID, p.Responses, []catalog.Model{
		{ID: "gpt-6.3-astra", Images: true, InputModalities: []string{"text", "image", "audio"}},
		{ID: "gpt-5.5", Images: true, InputModalities: []string{"text", "image"}},
		{ID: "ear", ImageInput: &no, InputModalities: []string{"text", "audio", "video"}},
	}); err != nil {
		t.Fatal(err)
	}
	gem := provider.Provider{ID: "gem", Name: "Gem", Key: "k", Gemini: "http://127.0.0.1:2/v1beta", Models: []string{"gemini-4-carbon"}}
	if err := provider.Save(gem); err != nil {
		t.Fatal(err)
	}
	if err := catalog.SaveLive(gem.ID, gem.Gemini, []catalog.Model{{ID: "gemini-4-carbon", Images: true, InputModalities: []string{"text", "image", "audio"}}}); err != nil {
		t.Fatal(err)
	}
	a := omp(home)
	if err := a.Field("model").Set("magpie/resp/gpt-6.3-astra"); err != nil {
		t.Fatal(err)
	}
	check := func(api string, audio bool) {
		t.Helper()
		var file struct{ Providers map[string]ompProviderEntry }
		if err := yaml.Unmarshal([]byte(readFile(filepath.Join(home, ".omp", "agent", "models.yml"))), &file); err != nil {
			t.Fatal(err)
		}
		e := file.Providers[magpieID]
		models := map[string]ompModel{}
		for _, m := range e.Models {
			models[m.ID] = m
		}
		for id, want := range map[string][]string{
			"resp/gpt-6.3-astra": {"text", "image"},
			"resp/gpt-5.5":       {"text", "image"},
			"resp/ear":           {"text"},
		} {
			if audio && id != "resp/gpt-5.5" {
				want = append(want, "audio")
			}
			m := models[id]
			on := m.API
			if on == "" {
				on = e.API
			}
			if on != api || !slices.Equal(m.Input, want) {
				t.Errorf("omp %q, %s on %q takes %v, want %v on %s", version, id, on, m.Input, want, api)
			}
		}
	}
	check("openai-responses", true)
	for _, v := range []string{"19.8.14", "19.8.15"} {
		ms := ompProviderAt("http://127.0.0.1:3425", v).Models
		i := slices.IndexFunc(ms, func(m ompModel) bool { return m.ID == "gem/gemini-4-carbon" })
		if i < 0 || ms[i].API != "google-generative-ai" || slices.Contains(ms[i].Input, "audio") != (v == "19.8.15") {
			t.Errorf("omp %s: Gemini should have audio from 19.8.15", v)
		}
	}
	// The protocol picked in the agent's row overrides each model's.
	for _, c := range []struct {
		v, on string
		audio bool
	}{
		{"19.9.1", "anthropic-messages", false},
		{"19.8.0", "openai-completions", true},
		{"19.7.1", "openai-completions", false},
		{"19.6.0", "openai-responses", true},
		{"19.5.1", "openai-responses", false},
		{"", "openai-responses", false},
	} {
		version = c.v
		if err := a.Field("protocol").Set(c.on); err != nil {
			t.Fatal(err)
		}
		if err := a.Sync(); err != nil {
			t.Fatal(err)
		}
		check(c.on, c.audio)
	}
}
