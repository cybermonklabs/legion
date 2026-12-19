package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A failed step whose report names no step to return to, with no step of the type implementation
// before it, runs again itself, as one return, as the workflow core's returnPlace answers. Its task
// does not stop: it stays running at the step that failed, the issue stays in that step's phase,
// the step's role starts again, the task's count of returns rises by one, and the owner is told of
// no stop. The reviewer at step 3 of `implementer tester reviewer`, whose implementer's stored type
// is review (a type no plan writes, so no step before the reviewer is of the type implementation),
// requests changes; the linter at step 2 of `critic linter implementer` fails, with the critic at
// step 1 of the type review; and the critic itself fails at step 1, which has no step before it at
// all.
//
// The fault it catches is the stop of such a task (stopUnreturned, and returnOf answering a stop
// where returnTarget finds no step), under which each task stands stopped and its issue held.
func TestAFailedStepWithNoImplementationBeforeItRunsAgainAsOneReturn(t *testing.T) {
	t.Parallel()
	t.Run("the reviewer at step 3 requests changes", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester", "reviewer")
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, root.Key, TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
		if _, err := pool.Exec(t.Context(), "update plan_steps set type = 'review' where issue = $1 and task = 'a' and position = 1", root.Key); err != nil {
			t.Fatalf("store the implementer step's type as review: %v", err)
		}
		reviewers := roleStartsOf(t, pool, root.Key, claim.RoleReviewer)
		implementers := len(roleStartsOf(t, pool, root.Key, claim.RoleImplementer))

		reviewRequestsChanges(t, pool, engine, root.Key)

		assertRanAgain(t, pool, engine, root.Key, phase.Reviewing, stepPlace(3))
		assertStartedAgain(t, claim.RoleReviewer, reviewers, roleStartsOf(t, pool, root.Key, claim.RoleReviewer))
		if got := len(roleStartsOf(t, pool, root.Key, claim.RoleImplementer)); got != implementers {
			t.Fatalf("the return started the implementer %d times, want none", got-implementers)
		}
	})
	for _, tc := range []struct {
		name string
		at   int
		role claim.Role
	}{{"the linter at step 2 fails", 2, "linter"}, {"the critic at step 1 fails", 1, "critic"}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := deploymentEngine()
			root := stepRoot(t, pool, phase.Step)
			seedStepsAt(t, pool, root.Key, root.Generation, tc.at, map[string]string{"critic": "review", "linter": "testing"}, "critic", "linter", "implementer")
			before := roleStartsOf(t, pool, root.Key, tc.role)

			move(t, pool, engine, root.Key, TriggerStepFailed, record.TaskPlace{}, record.PhaseRow{})

			assertRanAgain(t, pool, engine, root.Key, phase.Step, stepPlace(tc.at))
			assertStartedAgain(t, tc.role, before, roleStartsOf(t, pool, root.Key, tc.role))
		})
	}
}

// assertStartedAgain fails unless role's newest start after the return (after) sends a new entry,
// above every entry of its starts before it (before): the step runs again. A start still pending
// from before the return is replaced by the new one (record.Store.EnqueueStart: one start per
// wait), so the count of starts need not rise.
func assertStartedAgain(t *testing.T, role claim.Role, before, after []record.SuperviseRequest) {
	t.Helper()
	var last int64
	for _, start := range before {
		last = max(last, start.Entry)
	}
	if len(after) == 0 || after[len(after)-1].Entry <= last {
		t.Fatalf("the %s's starts after the return = %+v, want the newest to send an entry above %d", role, after, last)
	}
}

// assertRanAgain fails unless task a of key stands running at place, with its issue in p, held by
// nothing, one return counted, and no task-stopped notice queued: its failed step ran again itself.
func assertRanAgain(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, p phase.Phase, place record.TaskPlace) {
	t.Helper()
	task := taskOf(t, pool, engine, key)
	if task.State != record.TaskRunning || task.Place != place || task.StoppedReason != "" {
		t.Fatalf("task a of %s is %s at %+v (stopped %q), want running at %+v: the step runs again itself", key, task.State, task.Place, task.StoppedReason, place)
	}
	if task.Counts.Pass != 1 {
		t.Fatalf("task a of %s counts %+v, want one return", key, task.Counts)
	}
	if issue := issueOf(t, pool, engine, key); issue.Phase != p || issue.Hold != nil {
		t.Fatalf("%s stands in %s with hold %+v, want %s with no hold", key, issue.Phase, issue.Hold, p)
	}
	if notices := noticesOf(t, pool, key, "task-stopped"); len(notices) != 0 {
		t.Fatalf("the task-stopped notices = %+v, want none: nothing stopped", notices)
	}
}
