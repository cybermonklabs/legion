package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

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

func TestAStopOfAStepThatWaitsStartsNothingAndStopsNothingElse(t *testing.T) {
	t.Parallel()
	t.Run("the stop", func(t *testing.T) {
		t.Parallel()
		pool, engine, root, _ := stoppedWaiters(t)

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
