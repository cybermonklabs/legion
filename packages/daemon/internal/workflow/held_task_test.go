package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// failedClaimOf is the failure of the claim of agent on key, whose role is role, as the daemon
// applies it: with the claim, named as the daemon names it (intake.NamedClaim: none for the role's
// own token), its cause, its counters and their limits.
func failedClaimOf(t *testing.T, key string, role claim.Role, agent claim.Agent) intake.ClaimFailed {
	t.Helper()
	failed := failedClaim(key, role)
	named, err := record.SuperviseClaimNamed("legion", key, role, agentClaim(t, key, agent))
	if err != nil {
		t.Fatalf("the claim of %s on %s as the daemon names it: %v", agent, key, err)
	}
	failed.Claim = named
	return failed
}

// assertHeld fails unless task of tasks is held at place for reason.
func assertHeld(t *testing.T, tasks map[string]record.PlanTask, task string, place record.TaskPlace, reason record.HoldReason) {
	t.Helper()
	assertTask(t, tasks, task, record.TaskHeld, place)
	if got := tasks[task].HoldReason; got != reason {
		t.Fatalf("task %s is held for %q, want %q", task, got, reason)
	}
}

// assertRuns fails unless task of tasks runs at place with no hold reason.
func assertRuns(t *testing.T, tasks map[string]record.PlanTask, task string, place record.TaskPlace) {
	t.Helper()
	assertTask(t, tasks, task, record.TaskRunning, place)
	if got := tasks[task].HoldReason; got != "" {
		t.Fatalf("task %s runs holding the reason %q, want none", task, got)
	}
}

// A stopped task holds its issue only where no other task runs, and the write that puts the issue
// in held dates that hold at the engine's clock (record.Hold.Since, holdBegan), as every move into
// held does. The plan seedRolesAToE writes, where the first step starts a and b and b's pass leaves
// b done and starts c at its reviewer's step, is read three ways. In the first, the owner's stop of
// c while a runs holds c alone: the issue stands where a runs, with no hold and no time. An hour
// later a's implementation passes, a is done with no task running, and the move leaves the issue
// held for c's stop, which its write dates at the move. In the second, the owner's stop of a leaves
// c running; the stop of c an hour later puts the issue in held for both stops, which its write
// dates at c's stop, not at a's, which held no issue. In the third, a is stopped too, an hour after
// c, which holds the issue for both stops at that moment. d, which needs a and c, waits at no act,
// and stands at admitted, not held (TaskScope.standing), as a task that waits while another task
// has started does. The owner's stop of d an hour later leaves the issue held, so its hold keeps
// the moment it began.
//
// The fault it catches is a hold of the issue that begins at no moment, or at a write that found
// the issue held already (its controls: arrive dating only a hold it was given, which leaves the
// first hold with no time; and stopTask reading where the stopped task stood for the phase the
// issue stood in, `left := s.at()` for `left := stood.Phase`, under which d's stop reads admitted
// and dates the third hold again at the stop).
func TestTheIssueHeldForAStoppedTaskIsDatedWhereItsWriteHoldsIt(t *testing.T) {
	t.Parallel()
	later := stepClock.Add(time.Hour)
	// held fails unless key stands held with its hold begun at want, why being the step the test
	// reads it after, and answers the issue.
	held := func(t *testing.T, pool *pgxpool.Pool, key, why string, want time.Time) record.Issue {
		t.Helper()
		issue := storedIssue(t, pool, key)
		if issue.Phase != phase.Held || issue.Hold == nil || issue.Hold.Since == nil || !issue.Hold.Since.Equal(want) {
			t.Fatalf("%s %s stands in %s with hold %+v, want held with its hold begun at %s", key, why, issue.Phase, issue.Hold, want.Format(time.RFC3339))
		}
		return issue
	}
	// dated is how many hold times the store holds for key (issue_holds).
	dated := func(t *testing.T, pool *pgxpool.Pool, key string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(t.Context(), "select count(*) from issue_holds where issue = $1", key).Scan(&n); err != nil {
			t.Fatalf("count the hold times of %s: %v", key, err)
		}
		return n
	}
	// cRuns is the plan at the point c starts: a runs at its implementer's step and c at its
	// reviewer's, b done.
	cRuns := func(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue) {
		t.Helper()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedRolesAToE(t, pool, root)
		firstStep(t, pool, engine, root.Key)
		taskMoves(t, pool, engine, root.Key, "b", TriggerTesterPassed, "")
		tasks := tasksOf(t, pool, engine, root.Key)
		assertRuns(t, tasks, "a", stepPlace(1))
		assertTask(t, tasks, "b", record.TaskDone, stepPlace(1))
		assertRuns(t, tasks, "c", stepPlace(1))
		return pool, engine, root
	}

	t.Run("a's move to done leaves the issue held for c's stop", func(t *testing.T) {
		pool, engine, root := cRuns(t)
		mustTake(t, "the owner's stop of c", applyFacts(t, pool, engine)("stop-c", ownersStop(t, root, "c")))
		tasks := tasksOf(t, pool, engine, root.Key)
		assertRuns(t, tasks, "a", stepPlace(1))
		assertTask(t, tasks, "c", record.TaskStopped, stepPlace(1))
		if issue := storedIssue(t, pool, root.Key); issue.Phase == phase.Held || issue.Hold != nil || dated(t, pool, root.Key) != 0 {
			t.Fatalf("%s after c's stop stands in %s with hold %+v and %d hold times, want it running where a runs, with no hold and no time",
				root.Key, issue.Phase, issue.Hold, dated(t, pool, root.Key))
		}

		clockReads(engine, later)
		taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")

		tasks = tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "a", record.TaskDone, stepPlace(1))
		assertTask(t, tasks, "c", record.TaskStopped, stepPlace(1))
		issue := held(t, pool, root.Key, "after a's implementation passed", later)
		if issue.Hold.From != phase.Reviewing || issue.Hold.Reason != record.HoldTaskStopped {
			t.Fatalf("%s after a's implementation passed is held %+v, want held from reviewing for c's stop", root.Key, issue.Hold)
		}
	})

	t.Run("c's stop leaves the issue held for a's stop", func(t *testing.T) {
		pool, engine, root := cRuns(t)
		mustTake(t, "the owner's stop of a", applyFacts(t, pool, engine)("stop-a", ownersStop(t, root, "a")))
		assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskStopped, stepPlace(1))
		if issue := storedIssue(t, pool, root.Key); issue.Phase == phase.Held || issue.Hold != nil || dated(t, pool, root.Key) != 0 {
			t.Fatalf("%s after a's stop stands in %s with hold %+v and %d hold times, want it running where c runs, with no hold and no time",
				root.Key, issue.Phase, issue.Hold, dated(t, pool, root.Key))
		}

		clockReads(engine, later)
		mustTake(t, "the owner's stop of c", applyFacts(t, pool, engine)("stop-c", ownersStop(t, root, "c")))

		tasks := tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "a", record.TaskStopped, stepPlace(1))
		assertTask(t, tasks, "c", record.TaskStopped, stepPlace(1))
		held(t, pool, root.Key, "after c's stop", later)
	})

	t.Run("d's stop keeps the moment the stops' hold of the issue began", func(t *testing.T) {
		pool, engine, root := cRuns(t)
		apply := applyFacts(t, pool, engine)
		mustTake(t, "the owner's stop of c", apply("stop-c", ownersStop(t, root, "c")))
		clockReads(engine, later)
		mustTake(t, "the owner's stop of a", apply("stop-a", ownersStop(t, root, "a")))
		tasks := tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "a", record.TaskStopped, stepPlace(1))
		assertTask(t, tasks, "c", record.TaskStopped, stepPlace(1))
		assertTask(t, tasks, "d", record.TaskWaiting, record.TaskPlace{})
		held(t, pool, root.Key, "after a's stop, with c stopped", later)
		var dAt phase.Phase
		var dHold *record.Hold
		onTask(t, pool, engine, root.Key, "d", func(_ context.Context, _ pgx.Tx, s TaskScope) error {
			dAt, dHold = s.standing()
			return nil
		})
		if dAt != phase.Admitted || dHold != nil {
			t.Fatalf("task d of %s stands in %s with hold %+v, want admitted with no hold", root.Key, dAt, dHold)
		}

		clockReads(engine, later.Add(time.Hour))
		mustTake(t, "the owner's stop of d", apply("stop-d", ownersStop(t, root, "d")))

		tasks = tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "a", record.TaskStopped, stepPlace(1))
		assertTask(t, tasks, "c", record.TaskStopped, stepPlace(1))
		assertTask(t, tasks, "d", record.TaskStopped, record.TaskPlace{})
		held(t, pool, root.Key, "after the owner's stop of d", later)
	})
}
