package workflow

// The work of each task of a plan of several stands on its own when the steps that run are of
// different roles, so every fact of a role reaches the step of one task: a stop or a failed claim
// holds its own task alone, a task starts once its needs are done, a version adds, changes, removes
// and starts tasks again by the state of each, a parent's wait holds the start of each task, each
// task keeps its own counts, and a retry is told its own task's new text.

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A failed claim of the one task of a plan of one holds that task, and its issue with it, since no
// other task runs: task a, `implementer reviewer`, at its review. The claim of its reviewer fails:
// a is held at its review for the failed claim, the issue stands held, and the owner's held notice
// names no task, since the plan holds no choice of them (heldSummary): its summary is empty, as a
// run with no plan rows says.
//
// The fault it catches is a held notice of a plan of one task that names the task (its control,
// ctl-names-task.patch: textNamesTask true for every plan with rows, so the summary reads
// `task a, step 2`).
func TestAFailedClaimOfThePlansOneTaskNamesNoTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Reviewing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)})

	mustTake(t, "the failure of a's reviewer", applyFacts(t, pool, engine)("reviewer-failed", failedClaim(root.Key, claim.RoleReviewer)))

	assertHeld(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(2), "")
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Held || issue.Hold == nil {
		t.Fatalf("%s after a's reviewer failed stands in %s (hold %+v), want held", root.Key, issue.Phase, issue.Hold)
	}
	if held := noticesOfKind(t, pool, root.Key, "held"); len(held) != 1 || held[0].Role != claim.RoleReviewer || held[0].Summary != "" {
		t.Fatalf("the held notices of %s = %+v, want one of the reviewer's hold that names no task", root.Key, held)
	}
}

// childrenTasks seeds LEGION-208 in implementing, its tasks a, `implementer reviewer`, and b,
// `tester reviewer`, running at their first steps, and c, `implementer:c`, which needs both,
// waiting, with a Dispatch child of LEGION-208 open.
