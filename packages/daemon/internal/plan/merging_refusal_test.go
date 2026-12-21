package plan

import (
	"reflect"
	"testing"
)

// Supported refuses a plan with more than one merging task and lists those tasks. This applies
// when a needed task says it merges and when two top-level tasks have no needer. A plan with one
// merging task gets no such refusal.
//
// The fault it catches is a refusal that lists no merging tasks when several would merge.
// The control is Supported without the manyMerges check, under which the rows
// "a needed task merges explicitly" and "two tasks that no task needs" fail.
func TestAPlanWithSeveralMergesIsRefusedUntilTheLift(t *testing.T) {
	t.Parallel()
	a, b, bNeedsA := stepsNeeding("a", "implementer reviewer acceptance:owner"),
		stepsNeeding("b", "implementer reviewer acceptance:owner"), stepsNeeding("b", "implementer reviewer acceptance:owner", "a")
	aMerges, aMergesFalse := stepsNeeding("a", "implementer reviewer acceptance:owner"), stepsNeeding("a", "implementer reviewer acceptance:owner")
	aMerges.Attributes["merges"] = "true"
	aMergesFalse.Attributes["merges"] = "false"

	twoSinks := Refusal{Reason: "the plan has 2 tasks that no task needs (a, b), and this release allows only one such task." + yet}
	twoMerges := Refusal{Reason: "the plan has 2 tasks that merge (a, b), and this release merges one task of an issue." + yet}
	for _, tc := range []struct {
		name   string
		blocks []Block
		want   []Refusal
	}{
		{"one task without merges", []Block{a}, nil},
		{`one task with merges="true"`, []Block{aMerges}, nil},
		{`one task with merges="false"`, []Block{aMergesFalse}, nil},
		{"a needed task merges explicitly", []Block{aMerges, bNeedsA}, []Refusal{twoMerges}},
		{"two tasks that no task needs", []Block{a, b}, []Refusal{twoSinks, twoMerges}},
		{"only the task with no needer merges", []Block{a, bNeedsA}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Supported(planOf(t, 1, tc.blocks...), Deployment{Roles: BuiltinRoles()}); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Supported =\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}
}
