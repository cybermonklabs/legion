package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A task that needs a task that merges by itself starts after that merge, unless it attests that
// task, which starts once the task's last step passed, also while the task waits at its merge's
// gate for that attestation (needsDone). A merges by itself; T, a tester alone, needs A and attests
// it; B, an implementer, needs A. While A's last step is open, neither starts. At A's merge gate and
// with A passed and not merged, T starts and B does not. Once A's merge was taken, both start.
//
// The fault it catches is B started on A's pass, before the merge it needs, or T held until a merge
// that waits for it (its control: needsDone reading a passed need as done whatever it merges, under
// which B starts when A passed and T never starts at the gate).
func TestATaskStartsAfterItsNeedsMergeUnlessItAttestsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		state     record.TaskState
		wait      record.StepWait
		attester  bool
		dependent bool
	}{
		{name: "last step still open", state: record.TaskRunning},
		{name: "last step passed at the merge gate", state: record.TaskRunning, wait: record.StepWaitAttestation, attester: true},
		{name: "passed steps but not yet merged", state: record.TaskPassed, attester: true},
		{name: "merge is done", state: record.TaskDone, attester: true, dependent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stored := &record.StoredPlan{TaskAttestations: true, Steps: map[string][]record.PlanStep{
				"a": {{Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation}, {Task: "a", Position: 2, Role: "reviewer", Type: plan.TypeReview}},
				"b": {{Task: "b", Position: 1, Role: "implementer", Type: plan.TypeImplementation}},
				"t": {{Task: "t", Position: 1, Role: "tester", Type: plan.TypeTesting}},
			}, Tasks: []record.PlanTask{
				{Task: "a", Merges: true, State: tc.state, StepWait: tc.wait, PassedHead: "a1", Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
				{Task: "b", Needs: []string{"a"}, State: record.TaskWaiting},
				{Task: "t", Needs: []string{"a"}, Attests: []string{"a"}, State: record.TaskWaiting},
			}}
			if tc.state == record.TaskDone {
				stored.Tasks[0].Place = record.TaskPlace{Kind: record.PlaceMerge}
			}
			for _, task := range []struct {
				id    string
				start bool
			}{{"t", tc.attester}, {"b", tc.dependent}} {
				row, _ := stored.TaskOf(task.id)
				if got := needsDone(stored, row); got != task.start {
					t.Errorf("needsDone(%s) with a %s = %t, want %t", task.id, tc.name, got, task.start)
				}
			}
		})
	}
}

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
	stored.Tasks[1].Place = record.TaskPlace{Kind: record.PlaceMerge}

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
