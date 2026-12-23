package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// waitingSteps seeds the stored waits of y and d. Task m runs its implementer keyed k; task y
// waits for the same agent, and d's tester still has a wait for branch preparation saved by the
// earlier release. Task z needs m, y and d and is the only task that merges. This answers the
// pool, engine, issue and function that applies a fact.
func waitingSteps(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue, func(string, intake.Fact) intake.Result) {
	t.Helper()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "c", steps: []string{"reviewer"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "m", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "y", steps: []string{"implementer:k", "tester:y"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "d", steps: []string{"tester"}, needs: []string{"c"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "z", steps: []string{"implementer", "tester:zt"}, needs: []string{"m", "y", "d"}, state: record.TaskWaiting})
	seedTaskBranch(t, pool, root.Key, "m", "legion/"+root.Key)
	seedTaskBranch(t, pool, root.Key, "y", "legion/"+root.Key+".y")
	seedTaskBranch(t, pool, root.Key, "d", "legion/"+root.Key+".d")
	seedRecord(t, pool, func(tx pgx.Tx) error {
		since := stepClock.Add(time.Second)
		return record.NewStore().SetStepWait(t.Context(), tx, root.Key, root.Generation, "y", record.StepWaitAgent, &since)
	})
	joinWaits(t, pool, root.Key, root.Generation, "d")
	return pool, engine, root, applyFactsRaw(t, pool, engine)
}

func stoppedWaiters(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue, func(string, intake.Fact) intake.Result) {
	t.Helper()
	pool, engine, root, apply := waitingSteps(t)
	for _, task := range []string{"y", "d"} {
		joinFactSpent(t, "the stop of task "+task, apply("stop-"+task, ownersStop(t, issueOf(t, pool, engine, root.Key), task)))
	}
	return pool, engine, root, apply
}

// y and d restarts them at their first steps: y still waits for busy agent k, while d's new
// implementer starts without a wait or a daemon request for branch preparation.
func TestAStopOfAStepThatWaitsStartsNothingAndStopsNothingElse(t *testing.T) {
	t.Parallel()
	lateEnd := func(root record.Issue) intake.TaskJoined {
		return intake.TaskJoined{Issue: root.Key, Generation: root.Generation, Task: "d", Branch: "legion/" + root.Key + ".d", Needs: []string{"c"}, Attempt: 1}
	}
	t.Run("the stop and the end of a join after it", func(t *testing.T) {
		t.Parallel()
		pool, engine, root, apply := stoppedWaiters(t)

		tasks := tasksOf(t, pool, engine, root.Key)
		for _, task := range []string{"y", "d"} {
			assertTask(t, tasks, task, record.TaskStopped, stepPlace(1))
			if tasks[task].StepWait != record.StepWaitNone || tasks[task].StepWaitSince != nil {
				t.Fatalf("stopped task %s holds the wait for %q since %v, want none: a stop ends the wait of its step", task, tasks[task].StepWait, tasks[task].StepWaitSince)
			}
		}
		if stops := superviseRowsOf(t, pool, root.Key, "step_stop"); len(stops) != 0 {
			t.Fatalf("the stops of steps queued for %s = %+v, want none: neither step that waited was ever delivered", root.Key, stops)
		}
		assertWaits(t, tasks, "m", stepPlace(1), record.StepWaitNone)

		joinFactSpent(t, "the end of d's join after its stop", apply("task-joined:stopped", lateEnd(root)))

		if starts := roleStartsOf(t, pool, root.Key, claim.RoleTester); len(starts) != 0 {
			t.Fatalf("the tester's starts of %s after the end of d's join of a stopped task = %+v, want none", root.Key, starts)
		}
		assertTask(t, tasksOf(t, pool, engine, root.Key), "d", record.TaskStopped, stepPlace(1))
	})
	t.Run("the end of a join of a task held while its step waits", func(t *testing.T) {
		t.Parallel()
		pool, engine, root, apply := waitingSteps(t)
		seedRecord(t, pool, func(tx pgx.Tx) error {
			records := record.NewStore()
			return records.HoldTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, "d"), record.HoldEscalated)
		})
		heldAndWaiting := func(when string) {
			t.Helper()
			d := tasksOf(t, pool, engine, root.Key)["d"]
			if d.State != record.TaskHeld || d.Place != stepPlace(1) || d.StepWait != record.StepWaitJoin {
				t.Fatalf("task d %s stands %s at %+v and waits for %q, want held at step 1 with its step waiting for its join", when, d.State, d.Place, d.StepWait)
			}
		}
		heldAndWaiting("before the end of its join (the case's premise)")

		joinFactSpent(t, "the end of d's join while d is held", apply("task-joined:held", lateEnd(root)))

		if starts := roleStartsOf(t, pool, root.Key, claim.RoleTester); len(starts) != 0 {
			t.Fatalf("the tester's starts of %s after the end of d's join of a held task = %+v, want none", root.Key, starts)
		}
		heldAndWaiting("after the end of its join")

		seedRecord(t, pool, func(tx pgx.Tx) error {
			records := record.NewStore()
			return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, "c"), stepPlace(1), record.TaskDone)
		})
		seedRecord(t, pool, func(tx pgx.Tx) error {
			records := record.NewStore()
			return records.ReleaseTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, "d"))
		})
		settleOnce(t, pool, engine, root.Key)
		starts := roleStartsOf(t, pool, root.Key, claim.RoleTester)
		if len(starts) != 1 {
			t.Fatalf("the tester's starts of %s after the end of d's join of the released task = %+v, want d's one", root.Key, starts)
		}
		assertStartOf(t, starts[0], "d")
	})
	t.Run("a later version that changes y and d", func(t *testing.T) {
		t.Parallel()
		pool, engine, root, apply := stoppedWaiters(t)
		seedRecord(t, pool, func(tx pgx.Tx) error {
			records := record.NewStore()
			return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, "c"), stepPlace(1), record.TaskDone)
		})

		mustTake(t, "version 2", apply("version-2", laterVersion(t, root.Key, root.Generation, 2,
			keyed(t, "c", "", []string{"reviewer"}), keyed(t, "m", "", []string{"implementer:k"}),
			keyed(t, "y", " Again.", []string{"implementer:k", "tester:y"}),
			keyed(t, "d", " Again.", []string{"implementer:d", "tester"}, "c"), keyed(t, "z", "", []string{"implementer", "tester:zt"}, "m", "y", "d"))))

		tasks := tasksOf(t, pool, engine, root.Key)
		assertWaits(t, tasks, "y", stepPlace(1), record.StepWaitAgent)
		assertWaits(t, tasks, "d", stepPlace(1), record.StepWaitNone)
		if starts := startsOfTask(t, pool, root.Key, claim.RoleImplementer, "d"); len(starts) != 1 {
			t.Fatalf("version 2 queued d's implementer starts %+v, want one", starts)
		}
		if rows := joinRowsOf(t, pool, root.Key); len(rows) != 0 {
			t.Fatalf("the task_branch rows of %s after version 2 = %v, want none", root.Key, rows)
		}
	})
}
