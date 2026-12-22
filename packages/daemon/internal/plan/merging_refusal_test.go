package plan

import (
	"slices"
	"testing"
)

// Independent tasks distinguish refusing a second merge from selecting only one merge.
// The dependent cases check that a needed task can opt in without merging by default.
func TestAPlanWithSeveralMergesIsTaken(t *testing.T) {
	t.Parallel()
	a, b, bNeedsA := taskNeeding("a"), taskNeeding("b"), taskNeeding("b", "a")
	aMerges := taskNeeding("a")
	aMerges.Attributes["merges"] = "true"
	for _, tc := range []struct {
		name    string
		blocks  []Block
		merging []string
	}{
		{"one task without merges", []Block{a}, []string{"a"}},
		{`one task with merges="true"`, []Block{aMerges}, []string{"a"}},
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
			if got := MergingOf(p, d); !slices.Equal(got, tc.merging) {
				t.Fatalf("MergingOf = %q, want %q", got, tc.merging)
			}
		})
	}
}
