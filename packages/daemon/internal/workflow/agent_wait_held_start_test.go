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
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// legacyWaitConversionStamp is the stamp of 20261218200127_legacy_agent_waits, the migration that
// gives each wait for an agent an earlier release wrote the workflow core's held start at the deploy.
// A release that ships no such migration has none at or above it.
const legacyWaitConversionStamp = 20261218200127

// missingHeldStarts names each task of s, the state the workflow core's loader gave for key, that
// runs and waits for its agent with no held start of its own: a waiter of that task at s's
// generation, at the task's place, of an episode other than 0, whose start obligation of that place
// the project's obligation table holds open at that generation. The open obligations are read from
// the store (core_live_obligations), not through the loader.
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

// waitingTasks is the tasks of s that run and wait for their agent.
func waitingTasks(s coreworkflow.State) []string {
	var waiting []string
	for _, task := range s.Tasks {
		if task.State == coreworkflow.TaskRunning && task.Wait == coreworkflow.WaitAgent {
			waiting = append(waiting, task.ID)
		}
	}
	return waiting
}

// poolWithoutLegacyWaitConversion is a database of its own with the current schema and the way
// back of legacyWaitConversionStamp applied. The fixtures write through current record helpers,
// which need the fixed-branch columns, but the legacy wait must be written with its mark at 0 as
// 20261217084907_core_agent_wait left it. It answers a pool with migratedPool's legacy-mode runs,
// and the store whose Migrate is the deploy that applies the conversion to the seeded wait.
func poolWithoutLegacyWaitConversion(t *testing.T) (*pgxpool.Pool, *store.Store) {
	t.Helper()
	pool := migratedPool(t)
	wayBack, err := migrations.WayBack(legacyWaitConversionStamp)
	if err != nil {
		t.Fatalf("read the way back of the legacy wait conversion: %v", err)
	}
	execSQL(t, pool, wayBack)
	st, err := store.Open(t.Context(), pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store for the legacy wait conversion: %v", err)
	}
	t.Cleanup(st.Close)
	return pool, st
}

// A running task that waits for its agent has a held start of its own in the state the workflow
// core's loader gives: a waiter of that task at the issue's generation and at the task's place, of
// an episode other than 0, whose start obligation the project's table holds open (the verification
// ledger's rows HC-4 and PG-K9). It holds after each writer that leaves a task waiting for its agent:
//
//   - the core's busy start: p's start finds k busy, as s does k (coreWait), and p waits on the
//     core's one wait for k;
//   - a re-admission's carry of that run to generation 2 (record.Store.CarryPlan, carried, and the
//     issue written at generation 2, as admit's readmit writes both);
//   - the deploy over a wait the release before wrote: y's step waits for k on its row alone, which
//     20261217084907_core_agent_wait marked 0, while x does k, and the deploy migrates the store
//     (store.Store.Migrate) as the daemon's boot does.
//
// The first and the third load a waiting task, so the check is not empty there. The fault it catches
// is a writer that leaves a step waiting for its agent on no wait of the core's, which the loader then
// gives with episode 0 (a carry that copies step_wait and not its mark, or no migration that
// converts a legacy wait), or skips (its control: the carry's or the migration's conversion taken
// out).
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

	t.Run("the deploy over a wait the release before wrote", func(t *testing.T) {
		t.Parallel()
		pool, st := poolWithoutLegacyWaitConversion(t)
		engine, _ := waitEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedKeyed(t, pool, root.Key, root.Generation,
			keyedTask{id: "x", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
			keyedTask{id: "y", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
			keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"x", "y"}, state: record.TaskWaiting})
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return engine.store.SetStepWait(t.Context(), tx, root.Key, root.Generation, "y", record.StepWaitAgent, &stepClock)
		})
		var mark int64
		if err := pool.QueryRow(t.Context(), `select agent_wait_effect from plan_tasks where issue = $1 and generation = $2 and task = 'y' and step_wait = 'agent'`,
			root.Key, int64(root.Generation)).Scan(&mark); err != nil || mark != 0 {
			t.Fatalf("y's row reads mark %d (%v) before the deploy, want a wait for its agent with mark 0: the case is not seeded", mark, err)
		}
		if applied, err := st.Migrate(t.Context()); err != nil || applied != 1 {
			t.Fatalf("deploy applied %d migrations (%v), want the legacy wait conversion alone", applied, err)
		}
		s := committedCoreState(t, pool, engine, root.Key)
		if waiting := waitingTasks(s); !slices.Equal(waiting, []string{"y"}) {
			t.Fatalf("the loaded state's tasks that wait for their agent are %v, want y: the case is not reached", waiting)
		}
		if missing := missingHeldStarts(t, pool, root.Key, s); len(missing) != 0 {
			t.Fatalf("after the deploy: %s", strings.Join(missing, "; "))
		}
	})
}
