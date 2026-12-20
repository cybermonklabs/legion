package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A failed claim of a phase worker holds nothing (R42: only a gone role or model refuses a start):
// its task runs on at the step it stands at, its issue stays in that step's phase with no hold, and
// the owner is told in the worker-died notice alone, with the failure, and in no held notice. Of a
// plan of one task, task a's reviewer fails at its review; of a plan of several, task b's
// reviewer-2 fails at b's review while task a implements, b on a branch of its own.
//
// The fault it catches is claimFailed's hold of the failed claim's task (holdTask with no reason,
// and the held notice beside the worker-died), under which the task stands held and the issue of
// one task stands held from reviewing.
func TestAFailedClaimHoldsNothing(t *testing.T) {
	t.Parallel()
	t.Run("the one task of a plan of one", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Reviewing)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)})

		mustTake(t, "the failure of a's reviewer", applyFacts(t, pool, engine)("reviewer-failed", failedClaimOf(t, root.Key, claim.RoleReviewer, "reviewer")))

		assertRuns(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(2))
		if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Reviewing || issue.Hold != nil {
			t.Fatalf("%s after a's reviewer failed stands in %s (hold %+v), want reviewing with no hold", root.Key, issue.Phase, issue.Hold)
		}
		assertFailureToldAlone(t, pool, root.Key, claim.RoleReviewer, phase.Reviewing)
	})
	t.Run("one task of a plan of several", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "b", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer-2", "reviewer-2"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
		seedRecord(t, pool, func(tx pgx.Tx) error {
			for _, task := range []string{"b", "a"} {
				if _, err := record.NewStore().AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, record.NewStore(), root.Key, root.Generation, task)); err != nil {
					return err
				}
			}
			return nil
		})
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 45,
			Branch: "legion/LEGION-208.b", HeadSHA: "head-b", Failing: []string{}})
		taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")

		mustTake(t, "the failure of b's reviewer", applyFacts(t, pool, engine)("reviewer-2-failed", failedClaimOf(t, root.Key, claim.RoleReviewer, "reviewer-2")))

		tasks := tasksOf(t, pool, engine, root.Key)
		assertRuns(t, tasks, "b", stepPlace(2))
		assertRuns(t, tasks, "a", stepPlace(1))
		if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing || issue.Hold != nil {
			t.Fatalf("%s after b's reviewer failed stands in %s (hold %+v), want implementing with no hold", root.Key, issue.Phase, issue.Hold)
		}
		assertFailureToldAlone(t, pool, root.Key, claim.RoleReviewer, phase.Reviewing)
	})
}

// assertFailureToldAlone fails unless the outbox holds for key one worker-died notice of role from
// at, carrying the failure, and no held notice.
func assertFailureToldAlone(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, at phase.Phase) {
	t.Helper()
	if held := noticesOfKind(t, pool, key, "held"); len(held) != 0 {
		t.Fatalf("the held notices of %s = %+v, want none: a failed claim holds nothing", key, held)
	}
	died := noticesOfKind(t, pool, key, "worker-died")
	if len(died) != 1 || died[0].Role != role || died[0].Phase != at || died[0].Failure == nil {
		t.Fatalf("the worker-died notices of %s = %+v, want one of the %s from %s carrying the failure", key, died, role, at)
	}
}
