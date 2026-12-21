package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A review's request for changes on a task with no step of the type implementation before its
// reviewer runs the review again (R7, LEGION 2026-12-18 15:01Z), by the rule the workflow core
// applies to a tester's fail (its returnPlace): the reviewer's run ends failed and returns to its
// own step, the task counts one return and stands running at the review, and the reviewer is owed
// a new entry, marked moved back. No task stops: the issue is not held, no process of the
// reviewer is stopped, and the owner is sent no task-stopped notice. The engine's review round
// makes this move (review.go's settleReview, the transition of TriggerReviewRejected), which the
// test calls as the round does.
func TestAReviewerRejectionWithNoImplementationStepRunsAgain(t *testing.T) {
	t.Parallel()
	pool, engine, root := reviewerRejection(t, true)
	reviewerEntry := roleEntryOf(t, pool, engine, root.Key, claim.RoleReviewer).Entry.Entry
	implementerBefore := len(roleStartsOf(t, pool, root.Key, claim.RoleImplementer))

	reviewRequestsChanges(t, pool, engine, root.Key)

	assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, stepPlace(3))
	if counts := taskOf(t, pool, engine, root.Key).Counts; counts.Pass != 1 {
		t.Fatalf("the task counts %+v after the rejection, want one return", counts)
	}
	if entry := roleEntryOf(t, pool, engine, root.Key, claim.RoleReviewer).Entry; entry.Entry != reviewerEntry+1 || !entry.MovedBack {
		t.Fatalf("the reviewer stands on entry %+v after the rejection, want entry %d, moved back", entry, reviewerEntry+1)
	}
	starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer)
	if len(starts) == 0 {
		t.Fatal("the rejection wrote no start of the reviewer, want the review's start of its new entry")
	}
	if start := starts[len(starts)-1]; start.Phase != phase.Reviewing || start.Entry != reviewerEntry+1 {
		t.Fatalf("the reviewer's last start = %+v, want a start of reviewing on entry %d", start, reviewerEntry+1)
	}
	if got := len(roleStartsOf(t, pool, root.Key, claim.RoleImplementer)); got > implementerBefore {
		t.Fatalf("the rejection wrote %d starts of the implementer, want none: no step before the reviewer takes the work", got-implementerBefore)
	}
	assertNoStop(t, pool, root.Key)
	assertReviewerEnded(t, pool, root.Key, 3)
}

// The control: the same rejection where the implementer's step stands before the reviewer, and the
// work returns to that step, as every other return does.
func TestAReviewerRejectionReturnsToTheImplementationStepBeforeIt(t *testing.T) {
	t.Parallel()
	pool, engine, root := reviewerRejection(t, false)
	implementerBefore := len(roleStartsOf(t, pool, root.Key, claim.RoleImplementer))

	reviewRequestsChanges(t, pool, engine, root.Key)

	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))
	if counts := taskOf(t, pool, engine, root.Key).Counts; counts.Pass != 1 {
		t.Fatalf("the task counts %+v after the rejection, want one return", counts)
	}
	if got := len(roleStartsOf(t, pool, root.Key, claim.RoleImplementer)); got != implementerBefore+1 {
		t.Fatalf("the rejection wrote %d starts of the implementer, want one", got-implementerBefore)
	}
	assertNoStop(t, pool, root.Key)
	assertReviewerEnded(t, pool, root.Key, 1)
}

// reviewerRejection walks task a of `implementer tester reviewer` to its review. Where
// noImplementation asks for it, the implementer's step is stored with the type review before the
// review rejects, so no step before the reviewer is of the type implementation. The type is
// forged: each failed step of a plan of this release comes after its implementer
// (plan.Supported), so only a stored type that no plan gives, or a role of the deployment before
// the implementer, has no step to take its work back.
func reviewerRejection(t *testing.T, noImplementation bool) (*pgxpool.Pool, *Engine, record.Issue) {
	t.Helper()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester", "reviewer")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
	if noImplementation {
		if _, err := pool.Exec(t.Context(), "update plan_steps set type = 'review' where issue = $1 and task = 'a' and position = 1", root.Key); err != nil {
			t.Fatalf("store the implementer step's type as review: %v", err)
		}
	}
	assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, stepPlace(3))
	return pool, engine, root
}

// assertNoStop fails unless key's record shows no stop of a task: no task-stopped notice and no
// stop of a step's process.
func assertNoStop(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	if notices := noticesOf(t, pool, key, "task-stopped"); len(notices) != 0 {
		t.Fatalf("the rejection told %+v, want no task-stopped notice", notices)
	}
	if stops := superviseRowsOf(t, pool, key, "step_stop"); len(stops) != 0 {
		t.Fatalf("the rejection stopped %+v, want no step's process stopped", stops)
	}
}

// assertReviewerEnded fails unless the last end key's step records hold of the reviewer's step is
// failed and returned to step returnedTo.
func assertReviewerEnded(t *testing.T, pool *pgxpool.Pool, key string, returnedTo int) {
	t.Helper()
	writes := stepWrites(t, pool, key)
	for i := len(writes) - 1; i >= 0; i-- {
		if end := writes[i]; isEnd(end) && end.Role == "reviewer" {
			if end.Kind != "step" || resultOf(end) != "failed" || end.ReturnedTo == nil || *end.ReturnedTo != returnedTo {
				t.Fatalf("the reviewer's last end = %+v (result %q), want failed, returned to step %d", end, resultOf(end), returnedTo)
			}
			return
		}
	}
	t.Fatalf("the step records of %s hold no end of the reviewer's step: %+v", key, writes)
}
