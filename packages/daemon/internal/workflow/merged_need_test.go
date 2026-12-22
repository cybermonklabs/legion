package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// The first step of a task that needs a task that merged by itself is told that it starts from the
// default branch, which holds that merge, and each need it still joins by its branch: of a, which
// merged by itself, and b, which does not merge, c needs a, e needs a and b, and f needs b. c is
// told it starts from main, which holds a's merge, and never a's branch; e from main joined with b's
// work on b's branch, and a conflict of b on e's join branch names b's branch; f from b's work on
// b's branch.
//
// The fault it catches is a first step told to start from the work of a need whose merge was taken,
// whose branch GitHub may have deleted (its control: startsFrom naming every need as the work it
// starts from, under which c is told it starts from the work of task a).
func TestTheFirstStepOfATaskWhoseNeedMergedStartsFromMain(t *testing.T) {
	t.Parallel()
	stored := textPlan(
		textTask{id: "z", needs: []string{"c", "e", "f"}, roles: []string{"implementer"}},
		textTask{id: "a", roles: []string{"implementer"}},
		textTask{id: "b", roles: []string{"implementer"}},
		textTask{id: "c", needs: []string{"a"}, roles: []string{"implementer"}},
		textTask{id: "e", needs: []string{"a", "b"}, roles: []string{"implementer"}, conflicts: []string{"b"}},
		textTask{id: "f", needs: []string{"b"}, roles: []string{"implementer"}})
	stored.Tasks[1].Merges, stored.Tasks[1].State, stored.Tasks[1].PassedHead = true, record.TaskDone, "a1"

	c := stepText(t, stored, "c", 1)
	holds(t, "first step of c", c, " This task starts from main, which holds the merge of task a.")
	lacks(t, "first step of c", c, "legion/LEGION-208.a", "the work of task a", "Open the pull request of this task against")

	e := stepText(t, stored, "e", 1)
	holds(t, "first step of e", e, " This task starts from main, which holds the merge of task a,"+
		" joined with the work of task b on its branch legion/LEGION-208.b.")
	holds(t, "first step of e", e, " GitHub could not join the work of task b into the join branch legion/LEGION-208.e.join,"+
		" the base of this task's pull request:")
	holds(t, "first step of e", e, `exact:"legion/LEGION-208.b"`)
	lacks(t, "first step of e", e, "legion/LEGION-208.a")

	holds(t, "first step of f", stepText(t, stored, "f", 1), " This task starts from the work of task b on its branch legion/LEGION-208.b.")
}
