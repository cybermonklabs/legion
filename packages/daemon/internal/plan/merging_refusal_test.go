package plan

import (
	"slices"
	"testing"
)

// Supported takes a plan with several tasks that each merge by itself, whatever their number: a
// needed task that says it merges beside the task that needs it, and two tasks that no task needs.
// Each such task merges as its own pull request (Merging), and a plan of one merging task is taken
// as before.
//
// The fault it catches is a refusal of a plan for the count of its merging tasks or of its tasks
// that no task needs (its controls: Supported with the release before's manySinks check, under
// which "two tasks that no task needs" is refused, and with its manyMerges check, under which both
// that row and "a needed task merges explicitly" are refused).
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
		{`one task with merges="false"`, []Block{aMergesFalse}, nil},
		{"a needed task merges explicitly", []Block{aMerges, bNeedsA}, []string{"a", "b"}},
		{"two tasks that no task needs", []Block{a, b}, []string{"a", "b"}},
		{"only the task with no needer merges", []Block{a, bNeedsA}, []string{"b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := planOf(t, 1, tc.blocks...)
			d := Deployment{Roles: BuiltinRoles()}
			if got := Supported(p, d); len(got) != 0 {
				t.Fatalf("Supported = %+v, want the plan taken", got)
			}
			roles := RolesOf(p, d)
			if got := Merging(p.Tasks, func(task Task) bool { return taskImplements(task, roles) }); !slices.Equal(got, tc.merging) {
				t.Fatalf("Merging = %q, want %q", got, tc.merging)
			}
		})
	}
}
