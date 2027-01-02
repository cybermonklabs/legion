package plan

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestWordsSpellEachStepAsAPlanWritesItAndNoStepAsAnEmptyList(t *testing.T) {
	got := Words([]Step{{Role: "implementer"}, {Role: "reviewer", Key: "r"}, {Role: "acceptance", Key: "owner"}})
	if want := []string{"implementer", "reviewer:r", "acceptance:owner"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Words = %q, want %q", got, want)
	}
	for _, none := range [][]Step{nil, {}} {
		wire, err := json.Marshal(Words(none))
		if err != nil || string(wire) != "[]" {
			t.Errorf("Words(%#v) on the wire = %s (%v), want []", none, wire, err)
		}
	}
}

func TestTheReachOfAJoin(t *testing.T) {
	t.Parallel()
	const F, T = false, true
	type reach struct{ at, want int }
	for _, tc := range []struct {
		name         string
		together     []bool
		ends, starts []reach
	}{
		{name: "a join at steps 3 to 4 of 5", together: []bool{F, F, F, T, F},
			ends: []reach{{3, 4}, {4, 4}, {1, 1}}, starts: []reach{{4, 3}, {3, 3}, {5, 5}}},
		{name: "a join of each of 3 steps", together: []bool{F, T, T},
			ends: []reach{{1, 3}}, starts: []reach{{3, 1}}},
		{name: "a task of one step", together: []bool{F},
			ends: []reach{{1, 1}}, starts: []reach{{1, 1}}},
		{name: "a join at the end of the task", together: []bool{F, F, T},
			ends: []reach{{2, 3}, {3, 3}}, starts: []reach{{3, 2}}},
		{name: "the last of 5 steps with no join", together: []bool{F, F, F, F, F},
			ends: []reach{{5, 5}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			n := len(tc.together)
			together := func(place int) bool {
				if place < 2 || place > n {
					t.Errorf("together(%d) asked of a task of %d steps, want only places 2 to %d: the step at place 1 runs together with no step before it", place, n, n)
					return false
				}
				return tc.together[place-1]
			}
			for _, r := range tc.ends {
				if got := JoinEnd(n, r.at, together); got != r.want {
					t.Errorf("JoinEnd(%d, %d) over %v = %d, want %d", n, r.at, tc.together, got, r.want)
				}
			}
			for _, r := range tc.starts {
				if got := JoinStart(r.at, together); got != r.want {
					t.Errorf("JoinStart(%d) over %v = %d, want %d", r.at, tc.together, got, r.want)
				}
			}
		})
	}
}
