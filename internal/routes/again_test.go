package routes

import (
	"strings"
	"testing"
)

// A request that orders a pool a second time, over other seats, takes its
// turn there anew (Again): the first, over fewer seats, leaves no mark, so
// each seat gets its share and the pool moves on once a request.
func TestAgainTakesTheTurnAnew(t *testing.T) {
	for _, n := range []int{2, 3, 4, 5} {
		all := strings.Split("a b c d e", " ")[:n]
		seats := make([]Seat, n)
		ones, none := make([]int, n), make([]bool, n)
		for i, k := range all {
			seats[i], ones[i] = Seat{Key: k}, 10
		}
		t.Run("round", func(t *testing.T) {
			Forget()
			served := map[string]int{}
			for range 6 * n {
				Round("p", all[1:], ones[1:], none[1:])
				served[all[Round(Again("p"), all, ones, none)]]++
			}
			for _, k := range all {
				if served[k] != 6 {
					t.Errorf("of %d, %s picked %d times, want 6: %v", n, k, served[k], served)
				}
			}
		})
		t.Run("turn", func(t *testing.T) {
			Forget()
			served := map[string]int{}
			for range 6 * n {
				Rotate.Order("q", seats[1:])
				served[all[Rotate.Order(Again("q"), seats)[0]]]++
			}
			for _, k := range all {
				if served[k] != 6 {
					t.Errorf("of %d, %s first %d times, want 6: %v", n, k, served[k], served)
				}
			}
		})
	}
}

// With nothing picked before, or a pick that found every key resting, there
// is nothing to take back.
func TestAgainWithNothingToTakeBack(t *testing.T) {
	Forget()
	keys, ones := []string{"a", "b"}, []int{10, 10}
	up, down := []bool{false, false}, []bool{true, true}
	if got := Round(Again("p"), keys, ones, up); got != 0 {
		t.Fatalf("a pool not routed yet picked %d, want 0", got)
	}
	Round("p", keys, ones, down)
	if got := Round(Again("p"), keys, ones, up); got != 1 {
		t.Fatalf("after a and a pick of none it picked %d, want 1", got)
	}
}

// The first order of a nested rule's group didn't see the shared seat.
// The second one must start where the pool was before either (#12204),
// even if that wasn't the first seat, or it was refused for quota.
func TestAgainKeepsTheDrainSeat(t *testing.T) {
	for _, tc := range []struct {
		name     string
		strategy Strategy
	}{{"drain", Drain}, {"pace-drain", PaceDrain}} {
		t.Run(tc.name, func(t *testing.T) {
			Forget()
			t.Cleanup(func() { Forget() })
			a, b, c := Seat{Key: "a"}, Seat{Key: "b"}, Seat{Key: "c"}
			all, partial := []Seat{a, b, c}, []Seat{a, c}
			order := tc.strategy.Order
			order("p", []Seat{b, c})
			order("p", partial)
			order(Peek("p"), all)
			if got := order(Again("p"), all); got[0] != 1 {
				t.Fatalf("left b with quota: %v", got)
			}
			if got := order("p", all); got[0] != 1 {
				t.Fatalf("next request lost b: %v", got)
			}
			for _, pool := range []string{"before", "during"} {
				order(pool, []Seat{b, c})
				if pool == "before" {
					Drained("b")
				}
				order(pool, partial)
				if pool == "during" {
					Drained("b")
				}
				if got := order(Again(pool), all); got[0] == 1 {
					t.Fatalf("went back to b after a refusal %s replanning: %v", pool, got)
				}
			}
		})
	}
}

// Ordering again reuses this request's probe number, not the last
// request's, and counts once even if the first order couldn't probe.
func TestFastestReusesTheRequestsProbe(t *testing.T) {
	Forget()
	t.Cleanup(func() { Forget() })
	all := []Seat{{Key: "a"}, {Key: "b"}, {Key: "c"}}
	for range ProbeEvery - 1 {
		Fastest.Order("p", all)
	}
	var turn ProbeTurn
	s := Fastest.WithProbe(&turn)
	if got := s.Order("p", all[1:]); got[0] != 1 {
		t.Fatalf("wanted c to probe first: %v", got)
	}
	if got := s.Order(Peek("p"), all); got[0] != 0 {
		t.Fatalf("the preview replayed an old turn: %v", got)
	}
	for range ProbeEvery {
		Fastest.Order("p", all) // other requests, right through c's turn
	}
	if got := s.Order("p", all); got[0] != 1 {
		t.Fatalf("wanted b on the full list: %v", got)
	}
	var noSeat ProbeTurn
	next := Fastest.WithProbe(&noSeat)
	for range ProbeEvery - 1 {
		if got := Fastest.Order("p", all); got[0] != 0 {
			t.Fatalf("reordering moved the probe count: %v", got)
		}
	}
	next.Order("p", []Seat{{TTFT: 1}, {TTFT: 2}})
	if got := next.Order("p", all); got[0] != 1 {
		t.Fatalf("first order with no seat to probe lost the turn: %v", got)
	}
	ProbeKept("p", true)
	if got := Fastest.Order("p", all); got[0] != 1 {
		t.Fatalf("a kept probe didn't go to b again: %v", got)
	}
}
