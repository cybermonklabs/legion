package plan

import (
	"encoding/json"
	"reflect"
	"testing"
)

// Words is the one spelling of steps that the settings, register_plan's answer, a plan node and
// `legion config check` show: each step as a plan writes it, in order, and no step as an empty
// list on the wire, never null.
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

// TestTheReachOfAJoin holds the one Go rule of how far a join reaches, which plan's joins, the
// workflow's Walk.joinAt and joinedTable, and its start of a held retro each read: JoinEnd is the
// place of the last step that runs together with the step at a place, and JoinStart the place of
// the first step of its join, each that place itself where the step runs alone. Neither asks
// together of a place outside 2 to n, the count of steps: the step at place 1 runs together with
// no step before it, whatever its stored flag says.
func TestTheReachOfAJoin(t *testing.T) {
	t.Parallel()
	const F, T = false, true
	type reach struct{ at, want int }
	for _, tc := range []struct {
		name string
		// together[p-1] says whether the step at place p runs together with the step before it.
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
