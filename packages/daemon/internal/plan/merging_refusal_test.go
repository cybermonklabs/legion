package plan

import (
	"reflect"
	"testing"
)

// Legion takes a plan in which several tasks merge (R12): a needed task that says it merges, and
// two tasks that no task needs, each of which merges by itself. Merging lists each such task.
//
// The fault it catches is a refusal of a plan for its count of merging tasks or of tasks that no
// task needs. Its control is Supported with the release before's two refusals (manySinks and
// manyMerges), under which the rows "a needed task merges explicitly" and "two tasks that no task
// needs" are refused.
func TestAPlanWithSeveralMergesIsTaken(t *testing.T) {
	t.Parallel()
	a, b, bNeedsA := taskNeeding("a"), taskNeeding("b"), taskNeeding("b", "a")
	aMerges, aMergesFalse := taskNeeding("a"), taskNeeding("a")
	aMerges.Attributes["merges"] = "true"
	aMergesFalse.Attributes["merges"] = "false"

	for _, tc := range []struct {
		name    string
		blocks  []Block
		merging []string
	}{
		{"one task without merges", []Block{a}, []string{"a"}},
		{`one task with merges="true"`, []Block{aMerges}, []string{"a"}},
		{`one task with merges="false"`, []Block{aMergesFalse}, []string{"a"}},
		{"a needed task merges explicitly", []Block{aMerges, bNeedsA}, []string{"a", "b"}},
		{"two tasks that no task needs", []Block{a, b}, []string{"a", "b"}},
		{"only the task with no needer merges", []Block{a, bNeedsA}, []string{"b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := planOf(t, 1, tc.blocks...)
			if got := Refusals(p, Deployment{Roles: BuiltinRoles()}); len(got) != 0 {
				t.Fatalf("Refusals = %+v, want none", got)
			}
			if got := Merging(p.Tasks); !reflect.DeepEqual(got, tc.merging) {
				t.Fatalf("Merging = %q, want %q", got, tc.merging)
			}
		})
	}
}
