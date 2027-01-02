package gateway

import (
	"fmt"
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/routes"
)

// hard lists neon before routine does, but mid's rule puts it back in routine.
func nestedSharedGroup(t *testing.T, routing string, names []string) {
	t.Helper()
	fresh(t)
	rotateModelsUp(t, "po", "opus")
	var members []string
	for _, m := range names {
		rotateModelsUp(t, "p"+m, m)
		members = append(members, "p"+m+"/"+m)
	}
	for _, g := range []provider.Group{
		{Name: "hard", Members: []string{"po/opus", "pneon/neon"}, Routing: provider.Ordered},
		{Name: "routine", Members: members, Routing: routing},
		{Name: "mid", Members: []string{"group/hard", "group/routine"}, Routing: provider.Ordered,
			Patience: -1, Rules: []provider.Rule{{Use: "group/routine", Tokens: 1}}},
		{Name: "top", Members: []string{"group/mid"}, Routing: provider.Ordered, Patience: -1},
	} {
		if err := provider.SaveGroup(g); err != nil {
			t.Fatal(err)
		}
	}
}

// A nested rule naming a group routed in turn, or by weight, that shares a
// member with an earlier group gives each of its members an equal share of
// the requests: planning that group again for the shared member takes no
// second turn in the request (#12115).
func TestNestedRuleNamingARoundGroupSharingAMemberIsFair(t *testing.T) {
	names := []string{"neon", "sonnet", "haiku", "flash"}
	for _, routing := range []string{provider.Rotate, provider.Weighted} {
		for n := 2; n <= len(names); n++ {
			t.Run(fmt.Sprintf("%s_%d", routing, n), func(t *testing.T) {
				nestedSharedGroup(t, routing, names[:n])
				s := New()
				got := ""
				for i := range 4 * n {
					_, body := postAs(t, s, fmt.Sprintf("nround-%d", i), `{"model":"group/top","messages":[{"role":"user","content":"hello"}]}`)
					got += servedModel(body)
				}
				for _, m := range names[:n] {
					if c := strings.Count(got, m+" "); c != 4 {
						t.Errorf("%s served %d of %d, want 4: %q", m, c, 4*n, got)
					}
				}
			})
		}
	}
}

// A rule in mid gives the shared neon back to routine. The first plan
// (just sonnet, or sonnet and haiku) must not move routine off neon or spend a
// second request toward the next speed probe (#12204).
func TestNestedRuleKeepsTheSharedMemberAndProbeTurn(t *testing.T) {
	names := []string{"neon", "sonnet", "haiku"}
	for _, routing := range []string{provider.Drain, provider.PaceDrain, provider.Fastest} {
		for _, n := range []int{2, 3} {
			t.Run(fmt.Sprintf("%s_%d", routing, n), func(t *testing.T) {
				nestedSharedGroup(t, routing, names[:n])
				s := New()
				for i := 1; i <= 2*routes.ProbeEvery; i++ {
					group, want := "top", "neon "
					if i == 1 {
						group = "routine" // put the pool on neon directly
					}
					if routing == provider.Fastest && i%routes.ProbeEvery == 0 {
						want = names[1+(i/routes.ProbeEvery-1)%(n-1)] + " "
					}
					code, body := postAs(t, s, fmt.Sprintf("nested-%d", i), `{"model":"group/`+group+`","messages":[{"role":"user","content":"hello"}]}`)
					if got := servedModel(body); code != 200 || got != want {
						t.Fatalf("request %d through %s: %d %q, want %q", i, group, code, got, want)
					}
				}
			})
		}
	}
}

// Keys ordered for two models count toward the same provider's probes.
// Reordering one must not take the other model's probe back, even if
// both candidates also carry a parent group's count.
func TestRetakeOnlyTheReplannedModelsProbe(t *testing.T) {
	fresh(t)
	p := provider.Provider{ID: "p", Routing: provider.Fastest}
	seats := []routes.Seat{{Key: "a"}, {Key: "b"}}
	for range routes.ProbeEvery - 1 {
		routes.Fastest.Order(p.ID, seats)
	}
	cs := []candidate{{p: p, rest: "a", model: "x"}, {p: p, rest: "b", model: "x"}}
	x := provider.Member{Provider: p, Model: "x", Effort: "low"}
	var pl planned
	ordered, _ := pl.weighMember(&x, cs, provider.Chat)
	if !probeLead(&ordered[0]) {
		t.Fatal("expected x's probe")
	}
	outer := speedProbe{pool: "group/outer"}
	ordered[0].probes = append(ordered[0].probes, outer)
	pl.reprobe = ordered
	for _, other := range []provider.Member{{Provider: p, Model: "y"}, {Provider: p, Model: "x", Effort: "high"}} {
		pl.weighMember(&other, cs, provider.Chat)
		if !probeLead(&ordered[0]) || routes.Fastest.Order(routes.Peek(p.ID), seats)[0] != 0 {
			t.Fatalf("reordering %s took %s's probe back", other.Spelled(), x.Spelled())
		}
	}
	replanned, _ := pl.weighMember(&x, cs, provider.Chat)
	if len(ordered[0].probes) != 1 || ordered[0].probes[0] != outer || probeLead(&ordered[0]) {
		t.Fatal("x's first probe mark survived or the outer pool lost its mark")
	}
	if !probeLead(&replanned[0]) {
		t.Fatal("replanning x lost its probe")
	}
}
