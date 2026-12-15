package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The legacy hand-on starts no step whose wait the workflow core owns, and that step still holds a
// later legacy step of its agent behind it: the same freed agent and FIFO as
// TestAFreedAgentTakesTheStepThatWaitedLongest, but p's wait (the oldest) is core-owned. Neither p
// nor q starts; q stays behind p rather than overtaking it. The control is that test itself, where
// p is legacy and starts.
func TestTheLegacyHandOnSkipsACoreOwnedWaiterButKeepsItsPlace(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "p", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "q", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "s", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"p", "q"}, state: record.TaskWaiting})
	seedTaskPRs(t, pool, root.Key, "s")
	t1, t2 := stepClock.Add(-2*time.Hour), stepClock.Add(-time.Hour)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := record.NewStore().SetStepWait(t.Context(), tx, root.Key, root.Generation, "p", record.StepWaitAgent, &t1); err != nil {
			return err
		}
		if err := record.NewStore().SetStepWait(t.Context(), tx, root.Key, root.Generation, "q", record.StepWaitAgent, &t2); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `update plan_tasks set agent_wait_effect = 5 where issue = $1 and generation = $2 and task = 'p'`,
			root.Key, int64(root.Generation))
		return err
	})

	taskMoves(t, pool, engine, root.Key, "s", TriggerImplementationReady, "")

	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "s", record.TaskDone, stepPlace(1))
	assertWaits(t, tasks, "p", stepPlace(1), record.StepWaitAgent)
	assertWaits(t, tasks, "q", stepPlace(1), record.StepWaitAgent)
	assertNothingStarted(t, pool, root.Key, "p", stepPlace(1))
	assertNothingStarted(t, pool, root.Key, "q", stepPlace(1))
}
