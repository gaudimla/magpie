package gateway

import (
	"slices"
	"testing"

	"github.com/yetone/magpie/internal/access"
	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/provider"
)

// A manual embedding group stands in for its members only for callers
// that can use it (#12046). An unrelated embedding stays visible.
func TestEmbeddingGroupDiscovery(t *testing.T) {
	fresh(t)
	for _, id := range []string{"one", "two", "other"} {
		p := provider.Provider{ID: id, Name: id, Chat: "https://" + id + ".example/v1", Key: "test", Models: []string{"chat"}}
		if err := provider.Save(p); err != nil {
			t.Fatal(err)
		}
		if err := catalog.SaveLive(id, p.Chat, []catalog.Model{{ID: "chat"}, {ID: "embed-1", Serves: catalog.ServesEmbedding}}); err != nil {
			t.Fatal(err)
		}
	}
	g := provider.Group{ID: "vectors", Name: "Vectors", Members: []string{"one/embed-1", "two/embed-1"}, Unlists: true}
	if err := provider.SaveGroup(g); err != nil {
		t.Fatal(err)
	}
	check := func(key string, want ...string) {
		t.Helper()
		for _, kind := range []string{"embedding", "all"} {
			code, _, raw := asKey(t, New().Handler(), key, "GET", "/v1/models?kind="+kind, "")
			if code != 200 {
				t.Fatalf("%d %s", code, raw)
			}
			var ids []string
			for _, row := range listRows(t, raw) {
				ends, _ := row["native_endpoints"].([]any)
				if row["id"] == "group/vectors" && (row["kind"] != "embedding" || key == "" && !slices.Equal(ends, []any{"/v1/embeddings"}) || key != "" && row["native_endpoints"] != nil) {
					t.Errorf("unexpected group: %v", row)
				}
				if row["kind"] == "embedding" {
					ids = append(ids, row["id"].(string))
				}
			}
			slices.Sort(ids)
			if !slices.Equal(ids, want) {
				t.Errorf("kind=%s: got %v, want %v", kind, ids, want)
			}
		}
	}
	check("", "group/vectors", "other/embed-1")
	keys, secrets := newCaller(t, "reader")
	for _, ref := range []string{"one/embed-1", "group/vectors"} {
		if _, err := access.Update("models-key", access.Change{Key: keys[0].ID, Models: []string{ref}}); err != nil {
			t.Fatal(err)
		}
		check(secrets[0], ref)
	}
	g.Unlists = false
	if err := provider.SaveGroup(g); err != nil {
		t.Fatal(err)
	}
	check("", "group/vectors", "one/embed-1", "other/embed-1", "two/embed-1")
	if err := provider.SwitchGroup(g.ID, false); err != nil {
		t.Fatal(err)
	}
	check("", "one/embed-1", "other/embed-1", "two/embed-1")
}
