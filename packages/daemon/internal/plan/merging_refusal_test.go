package plan

import (
	"reflect"
	"testing"
)

// Supported takes each task of the top level that no task needs, which merges by itself, however
// many there are. It refuses a task another task needs whose block says merges, naming that task
// and each task that needs it: such a task merges only with the tasks that need it in this
// release.
//
// The fault it catches is a plan of several tasks that merge by themselves refused (its control:
// Supported with the release before's refusal of more than one merge, under which the row "two
// tasks that no task needs" fails), and a needed task that says merges taken (its control:
// Supported without the refusal of such a task, under which the row "a needed task says merges"
// fails).
func TestEachTaskThatNoTaskNeedsMergesAndANeededTaskThatSaysMergesIsRefused(t *testing.T) {
	t.Parallel()
	a, b, bNeedsA := taskNeeding("a"), taskNeeding("b"), taskNeeding("b", "a")
	aMerges, aMergesFalse := taskNeeding("a"), taskNeeding("a")
	aMerges.Attributes["merges"] = "true"
	aMergesFalse.Attributes["merges"] = "false"

	neededMerges := Refusal{Task: "a", Reason: "task a says merges, and task b needs it." + yet}
	for _, tc := range []struct {
		name   string
		blocks []Block
		want   []Refusal
	}{
		{"one task without merges", []Block{a}, nil},
		{`one task with merges="true"`, []Block{aMerges}, nil},
		{`one task with merges="false"`, []Block{aMergesFalse}, nil},
		{"a needed task says merges", []Block{aMerges, bNeedsA}, []Refusal{neededMerges}},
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
