package workflow

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func missingHeldStarts(t *testing.T, pool *pgxpool.Pool, key string, s coreworkflow.State) []string {
	t.Helper()
	var missing []string
	for _, task := range s.Tasks {
		if task.State != coreworkflow.TaskRunning || task.Wait != coreworkflow.WaitAgent {
			continue
		}
		i := slices.IndexFunc(s.AgentWaiters, func(w coreworkflow.AgentWaiter) bool {
			return w.Task == task.ID && w.Generation == s.Generation && w.Place == task.At && w.Episode != 0
		})
		if i < 0 {
			missing = append(missing, fmt.Sprintf("%s at %d of generation %d has no waiter of its own among %+v", task.ID, task.At, s.Generation, s.AgentWaiters))
			continue
		}
		w := s.AgentWaiters[i]
		var open int
		if err := pool.QueryRow(t.Context(), `select count(*) from core_live_obligations
			where core = $1 and issue = $2 and generation = $3 and kind = 'start' and subject = $4 and episode = $5`,
			workflowcore.Name, key, s.Generation, fmt.Sprintf("%s/%s/%d/%s/agent-wait", key, task.ID, task.At, w.Role), int64(w.Episode)).Scan(&open); err != nil {
			t.Fatalf("read the open start obligation of %s's wait: %v", task.ID, err)
		}
		if open != 1 {
			missing = append(missing, fmt.Sprintf("%s at %d holds waiter %+v whose start obligation the table holds open %d times", task.ID, task.At, w, open))
		}
	}
	return missing
}

func waitingTasks(s coreworkflow.State) []string {
	var waiting []string
	for _, task := range s.Tasks {
		if task.State == coreworkflow.TaskRunning && task.Wait == coreworkflow.WaitAgent {
			waiting = append(waiting, task.ID)
		}
	}
	return waiting
}

func TestATaskThatWaitsForItsAgentIsLoadedWithItsOwnHeldStart(t *testing.T) {
	t.Parallel()
	busy := func(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue) {
		t.Helper()
		pool := migratedPool(t)
		engine, _ := waitEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedKeyed(t, pool, root.Key, root.Generation,
			keyedTask{id: "p", steps: []string{"implementer:k"}, state: record.TaskWaiting},
			keyedTask{id: "s", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
			keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"p", "s"}, state: record.TaskWaiting})
		coreWait(t, pool, engine, root.Key, "p", stepPlace(1), claim.RoleImplementer)
		return pool, engine, root
	}

	t.Run("the core's busy start", func(t *testing.T) {
		t.Parallel()
		pool, engine, root := busy(t)
		s := committedCoreState(t, pool, engine, root.Key)
		if waiting := waitingTasks(s); !slices.Equal(waiting, []string{"p"}) {
			t.Fatalf("the loaded state's tasks that wait for their agent are %v, want p: the case is not reached", waiting)
		}
		if missing := missingHeldStarts(t, pool, root.Key, s); len(missing) != 0 {
			t.Fatalf("after the core's busy start: %s", strings.Join(missing, "; "))
		}
	})

	t.Run("a re-admission's carry", func(t *testing.T) {
		t.Parallel()
		pool, engine, root := busy(t)
		next := root.Generation + 1
		seedRecord(t, pool, func(tx pgx.Tx) error {
			if err := engine.store.CarryPlan(t.Context(), tx, root.Key, root.Generation, next, true); err != nil {
				return err
			}
			issue, err := engine.store.Issue(t.Context(), tx, root.Key)
			if err != nil {
				return err
			}
			issue.Generation, issue.TreeGeneration, issue.ReadmittedGeneration = next, next, next
			return engine.WriteIssue(t.Context(), tx, *issue)
		})
		s := committedCoreState(t, pool, engine, root.Key)
		if s.Generation != int64(next) {
			t.Fatalf("the loaded state is of generation %d, want %d: the case is not reached", s.Generation, next)
		}
		if missing := missingHeldStarts(t, pool, root.Key, s); len(missing) != 0 {
			t.Fatalf("after the re-admission's carry: %s", strings.Join(missing, "; "))
		}
	})
}
