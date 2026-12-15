package plan

import (
	"reflect"
	"testing"
)

// Supported takes each task of the top level that no task needs, which merges by itself, however
// many there are, and takes a task another task needs whose block says merges: such a task merges
// by itself, and a task that needs it starts from its merge (the workflow's needsDone).
//
// The fault it catches is a plan of several tasks that merge refused for its count of merges.
func TestEachTaskThatNoTaskNeedsMergesAndANeededTaskThatSaysMergesIsTaken(t *testing.T) {
	t.Parallel()
	a, b, bNeedsA := taskNeeding("a"), taskNeeding("b"), taskNeeding("b", "a")
	aMerges, aMergesFalse := taskNeeding("a"), taskNeeding("a")
	aMerges.Attributes["merges"] = "true"
	aMergesFalse.Attributes["merges"] = "false"

	for _, tc := range []struct {
		name   string
		blocks []Block
		want   []Refusal
	}{
		{"one task without merges", []Block{a}, nil},
		{`one task with merges="true"`, []Block{aMerges}, nil},
		{`one task with merges="false"`, []Block{aMergesFalse}, nil},
		{"a needed task says merges", []Block{aMerges, bNeedsA}, nil},
		{`a needed task says merges="false"`, []Block{aMergesFalse, bNeedsA}, nil},
		{"two tasks that no task needs", []Block{a, b}, nil},
		{"only the task with no needer merges", []Block{a, bNeedsA}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Supported(planOf(t, 1, tc.blocks...), Deployment{Roles: BuiltinRoles()}); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Supported =\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}
}
