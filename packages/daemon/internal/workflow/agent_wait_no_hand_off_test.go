package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A fact's settle hands the workflow core no start of a step that waits for its agent on a wait
// the core does not own (INFRA-6532's ledger rows HC-F9 and PG-E3): between the fact's acts and its
// settle, no core event comes that is not one of the fact's acts. Tasks p, q and s each have one
// step of the implementer keyed k, s does k, and p and q wait for k on rows the core holds no
// obligation for: p's as a release before the core wrote it (mark 0), q's with the mark of a wait
// whose obligation is gone (mark 5). s's implementation passes, which frees k, and the fact settles
// the issue (Events.Settle, then, once the settle's starts are given, Events.AgentAvailable). The
// core opens no obligation of p or q, makes no start of either, and neither row's wait or mark is
// written.
//
// The fault it catches is a settle that adopts such waits, handing the core each one as a busy start
// before its Settle (at 3b148a7a: Events.adoptWaits, corerun/workflowcore/events.go:76, :126-159),
// under which p's step starts on k and q waits on a wait the core opened for it (its control: that
// adoption put back before the settle).
func TestAFactsSettleHandsTheCoreNoStartOfAWaitItDoesNotOwn(t *testing.T) {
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
		if err := engine.store.SetStepWait(t.Context(), tx, root.Key, root.Generation, "p", record.StepWaitAgent, &t1); err != nil {
			return err
		}
		if err := engine.store.SetStepWait(t.Context(), tx, root.Key, root.Generation, "q", record.StepWaitAgent, &t2); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `update plan_tasks set agent_wait_effect = 5 where issue = $1 and generation = $2 and task = 'q'`,
			root.Key, int64(root.Generation))
		return err
	})
	marks := func() map[string]int64 {
		t.Helper()
		rows, err := pool.Query(t.Context(), `select task, agent_wait_effect from plan_tasks
			where issue = $1 and generation = $2 and task in ('p', 'q') and step_wait = 'agent'`, root.Key, int64(root.Generation))
		if err != nil {
			t.Fatalf("read p's and q's waits: %v", err)
		}
		marked := map[string]int64{}
		var task string
		var mark int64
		if _, err := pgx.ForEachRow(rows, []any{&task, &mark}, func() error {
			marked[task] = mark
			return nil
		}); err != nil {
			t.Fatalf("read p's and q's waits: %v", err)
		}
		return marked
	}
	seeded := marks()
	if seeded["p"] != 0 || seeded["q"] != 5 || len(seeded) != 2 {
		t.Fatalf("p and q wait for k with marks %v, want p with mark 0 and q with mark 5: the case is not seeded", seeded)
	}
	for _, task := range []string{"p", "q"} {
		if kinds := obligationsOf(t, pool, root.Key, task); len(kinds) != 0 {
			t.Fatalf("task %s holds the open obligations %v before the fact, want none: the case is not seeded", task, kinds)
		}
	}

	taskMoves(t, pool, engine, root.Key, "s", TriggerImplementationReady, "")

	assertTask(t, tasksOf(t, pool, engine, root.Key), "s", record.TaskDone, stepPlace(1))
	for _, task := range []string{"p", "q"} {
		if kinds := obligationsOf(t, pool, root.Key, task); len(kinds) != 0 {
			t.Errorf("task %s holds the open obligations %v after s's fact, want none: the settle handed the core a wait it does not own", task, kinds)
		}
		if starts := startsOfTaskStep(t, pool, root.Key, claim.RoleImplementer, task); len(starts) != 0 {
			t.Errorf("task %s's starts after s's fact = %+v, want none: the settle handed the core a wait it does not own", task, starts)
		}
	}
	if after := marks(); after["p"] != 0 || after["q"] != 5 || len(after) != 2 {
		t.Errorf("p and q wait for k with marks %v after s's fact, want each wait and mark as seeded (p 0, q 5)", after)
	}
}
