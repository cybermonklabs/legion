package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A step whose row keeps the mark of a core wait for its agent that the project's table no longer
// holds open (a stale mark: the wait's obligation is gone) is taken onto the core's one wait for
// that agent at the fact's settle, in its place in the queue: the same freed agent and FIFO as
// TestAFreedAgentTakesTheStepThatWaitedLongest, but p's wait (the oldest) carries mark 5 with no
// obligation behind it. When s frees k, p starts, once, and q keeps waiting behind it. z needs p, q
// and s, so z alone merges and s is done at its one step.
//
// The fault it catches is a settle that leaves a marked wait to a core wait that no longer exists
// (the deleted legacy hand-on's fence did): p and q then both wait for k forever.
func TestAWaitWhoseMarkNamesNoOpenObligationIsTakenInItsPlace(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "p", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "q", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "s", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"p", "q", "s"}, state: record.TaskWaiting})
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
	assertWaits(t, tasks, "p", stepPlace(1), record.StepWaitNone)
	assertWaits(t, tasks, "q", stepPlace(1), record.StepWaitAgent)
	if starts := startsOfTaskStep(t, pool, root.Key, claim.RoleImplementer, "p"); len(starts) != 1 {
		t.Fatalf("p's starts once s freed k = %+v, want one", starts)
	}
	assertNothingStarted(t, pool, root.Key, "q", stepPlace(1))
}
