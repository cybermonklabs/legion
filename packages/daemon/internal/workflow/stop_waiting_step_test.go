package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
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
