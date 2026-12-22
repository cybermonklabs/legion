package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A take of a merge that leaves another task of the plan unfinished selects the tasks it made ready
// once in its fact. m merges by itself (its block says so, record.PlanTask.Merges) and b needs it,
// so b waits at no act for m's own work on main. The owner's acceptance is m's last step, and
// GitHub merged m's own pull request #44 while m stood there. The case seeds that merge as rows and
// sends no pull request event (the event would select b at the merge: the core's beforeMerge and
// letsANewNeed), so b still waits. The owner's sign-off moves m into its merge, where the workflow
// core takes that merge (take_merge). b is unfinished, so the take is not the issue's last: m is
// done at its merge and the issue goes on.
// The step that took the merge selects b, whose need m is done with its work on main (the core's
// selectAfter); the plan defines b's first step, the checker, on the model m-b (loseCheckersModel),
// which lostChecker's deployment does not list, so the selection stops b before it gets a branch.
// The engine's write of the take (enterVerifying) runs inside that same fact, so it must leave the
// selection to the core's step: b is stopped once and its owner is told once.
//
// The fault it catches is a second selection in the fact: the engine's take asking the core's ready
// event again (Engine.ready from enterVerifying) beside the step's own start_ready, which stops b
// twice and tells the task-stopped notice twice, or fails the fact on the second stop. Its control
// is the engine's take selecting no ready task where the core's take_merge asked it.
func TestANonLastTakeSelectsItsReadyTasksOnce(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := lostChecker()
	root := stepRoot(t, pool, phase.Accepting)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "b", steps: []string{"checker"}, agents: []claim.Agent{"checker"}, needs: []string{"m"}, state: record.TaskWaiting},
		planTask{id: "m", steps: []string{"implementer:m", "acceptance:owner"}, agents: []claim.Agent{"impl-m", ""}, merges: true,
			state: record.TaskRunning, place: stepPlace(2)})
	loseCheckersModel(t, pool, root.Key)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().DeletePullRequest(t.Context(), tx, "sjawhar/legion", 42)
	})
	seedTaskPRs(t, pool, root.Key, "m")
	merged := pullRequestsOf(t, pool, root.Key)[44]
	merged.State, merged.MergeSHA = record.PullRequestMerged, "merge-44"
	seedPR(t, pool, merged)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().MarkRunStarted(t.Context(), tx, root.Key, root.Generation, root.Tree, stepClock, true)
	})

	signOff := rootsSignOff(t, pool, engine, root.Key)
	signOff.Task = "m"
	applyRefusingNothing(t, pool, engine, signOff)

	tasks := tasksOf(t, pool, engine, root.Key)
	if m := tasks["m"]; m.State != record.TaskDone || m.Place.Kind != record.PlaceMerge {
		t.Fatalf("m after the sign-off = %s at %+v, want done at its merge: the case's premise, the core's take of #44", m.State, m.Place)
	}
	why := lostCheckerWhy(1)
	if b := tasks["b"]; b.State != record.TaskStopped || b.StoppedReason != why {
		t.Fatalf("task b = %s stopped for %q, want stopped for %q", b.State, b.StoppedReason, why)
	}
	if stopped := noticesOf(t, pool, root.Key, "task-stopped"); len(stopped) != 1 || stopped[0].Role != "checker" {
		t.Fatalf("the task-stopped notices of %s = %+v, want exactly one, the checker's: the fact selects b once", root.Key, stopped)
	}
	if starts := roleStartsOf(t, pool, root.Key, "checker"); len(starts) != 0 {
		t.Fatalf("the checker's starts of %s = %+v, want none: the deployment no longer lists its model", root.Key, starts)
	}
}
