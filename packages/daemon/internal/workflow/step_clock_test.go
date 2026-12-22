package workflow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type observedStepClock struct {
	onEnd              func(int64, string, time.Time)
	onWait             func(string, uint64, string, string, time.Time)
	onHandOn           func(string, uint64, string, int64, time.Time)
	onForget           func(string, uint64, string)
	onForgetGeneration func(string, uint64)
}

func (c *observedStepClock) Ended(id int64, phase string, at time.Time) {
	if c.onEnd != nil {
		c.onEnd(id, phase, at)
	}
}
func (c *observedStepClock) Waited(issue string, generation uint64, task, phase string, at time.Time) {
	if c.onWait != nil {
		c.onWait(issue, generation, task, phase, at)
	}
}
func (c *observedStepClock) HandedOn(issue string, generation uint64, task string, id int64, at time.Time) {
	if c.onHandOn != nil {
		c.onHandOn(issue, generation, task, id, at)
	}
}
func (c *observedStepClock) Forget(issue string, generation uint64, task string) {
	if c.onForget != nil {
		c.onForget(issue, generation, task)
	}
}
func (c *observedStepClock) ForgetGeneration(issue string, generation uint64) {
	if c.onForgetGeneration != nil {
		c.onForgetGeneration(issue, generation)
	}
}
func (*observedStepClock) Started(int64, time.Time)   {}
func (*observedStepClock) FirstTurn(int64, time.Time) {}

func stepClockRegistry(clock metrics.StepClock) *metrics.Registry {
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	reg.SetStepClock(clock)
	return reg
}

func stepClockPlannerHandoff(ctx context.Context, tx pgx.Tx, engine *Engine, key string) error {
	issue, err := engine.store.Issue(ctx, tx, key)
	if err != nil {
		return err
	}
	s, err := firstScope(ctx, tx, engine, *issue)
	if err != nil {
		return err
	}
	pr, err := engine.scopePullRequest(ctx, tx, s)
	if err != nil {
		return err
	}
	return engine.transition(ctx, tx, s, TriggerPlannerCompleted, record.TaskPlace{}, record.PhaseRow{}, pr, "")
}

func TestWorkflowStepClockUsesCompletedPhase(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	root := stepRoot(t, pool, phase.Planning)
	seedAt(t, pool, root, phase.Planning)
	var rowID int64
	var ended string
	reg := stepClockRegistry(&observedStepClock{onEnd: func(id int64, phase string, _ time.Time) { rowID, ended = id, phase }})
	bootBefore(t, pool, engine)
	factTxOn(t, metrics.With(t.Context(), reg), pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return stepClockPlannerHandoff(ctx, tx, engine, root.Key)
	})
	var storedID int64
	if err := pool.QueryRow(context.Background(), "select id from outbox where issue=$1 and kind='supervise' and payload->>'role'='implementer'", root.Key).Scan(&storedID); err != nil {
		t.Fatal(err)
	}
	if rowID != storedID || rowID <= 0 || ended != "planning" {
		t.Fatalf("clock entry = (%d, %q), want (%d, planning)", rowID, ended, storedID)
	}
}

type stepClockWakeStore struct {
	record.Store
	wake func()
}

func (s stepClockWakeStore) EnqueueStart(ctx context.Context, tx pgx.Tx, row record.OutboxRow) (int64, error) {
	id, err := s.Store.EnqueueStart(ctx, tx, row)
	if err != nil {
		return 0, err
	}
	pg.OnCommit(ctx, s.wake)
	return id, nil
}

func TestWorkflowStepClockPrecedesStartWake(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	root := stepRoot(t, pool, phase.Planning)
	seedAt(t, pool, root, phase.Planning)
	var order []string
	reg := stepClockRegistry(&observedStepClock{onEnd: func(int64, string, time.Time) { order = append(order, "clock") }})
	engine.store = stepClockWakeStore{Store: engine.store, wake: func() { order = append(order, "wake") }}
	bootBefore(t, pool, engine)
	factTxOn(t, metrics.With(t.Context(), reg), pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		pg.OnCommit(ctx, func() { order = append(order, "ordinary") })
		return stepClockPlannerHandoff(ctx, tx, engine, root.Key)
	})
	if !slices.Equal(order, []string{"clock", "ordinary", "wake"}) {
		t.Fatalf("commit hooks = %v, want [clock ordinary wake]", order)
	}
}

func TestWorkflowStepClockDoesNotRecordRollback(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	root := stepRoot(t, pool, phase.Planning)
	seedAt(t, pool, root, phase.Planning)
	bootBefore(t, pool, engine)
	fired := false
	reg := stepClockRegistry(&observedStepClock{onEnd: func(int64, string, time.Time) { fired = true }})
	ctx := metrics.With(t.Context(), reg)
	abort := errors.New("abort the transition")
	err := store.TransactScoped(ctx, testpg.ForProject(pool), "roll back a timed handoff", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		ctx = engine.OpenFact(ctx)
		if err := stepClockPlannerHandoff(ctx, tx, engine, root.Key); err != nil {
			return err
		}
		if err := engine.SettleFact(ctx, tx); err != nil {
			return err
		}
		var queued int
		if err := tx.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'role' = 'implementer'`, root.Key).Scan(&queued); err != nil {
			return err
		}
		if queued != 1 {
			return fmt.Errorf("transaction about to roll back queued %d implementer starts, want 1", queued)
		}
		return abort
	})
	if !errors.Is(err, abort) {
		t.Fatalf("transition = %v, want abort", err)
	}
	if fired {
		t.Fatal("rolled-back transition started a clock")
	}
}

func TestWorkflowStepClockKeepsBusyAgentEnd(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "p", steps: []string{"implementer:p"}, state: record.TaskDone, place: stepPlace(1)},
		keyedTask{id: "x", steps: []string{"implementer", "tester:k"}, state: record.TaskWaiting},
		keyedTask{id: "y", steps: []string{"tester:k"}, needs: []string{"p"}, state: record.TaskWaiting},
		keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"x", "y"}, state: record.TaskWaiting})
	assertSupportedPlan(t, pool, root.Key, root.Generation)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return engine.store.DeletePullRequest(t.Context(), tx, root.Repo, 42)
	})
	seedTaskPRs(t, pool, root.Key, "p", "x", "y")
	firstStep(t, pool, engine, root.Key)
	var waitedAt, handedAt time.Time
	pending := false
	var rowID int64
	clock := &observedStepClock{
		onWait: func(issue string, generation uint64, task, from string, at time.Time) {
			if issue == root.Key && generation == root.Generation && task == "x" && from == string(phase.Implementing) {
				waitedAt, pending = at, true
			}
		},
		onHandOn: func(issue string, generation uint64, task string, id int64, at time.Time) {
			if issue == root.Key && generation == root.Generation && task == "x" && pending {
				rowID, handedAt = id, at
			}
		},
		onForget: func(issue string, generation uint64, task string) {
			if issue == root.Key && generation == root.Generation && task == "x" {
				pending = false
			}
		},
	}
	reg := stepClockRegistry(clock)
	move := func(task string, trigger TriggerKind) {
		t.Helper()
		bootBefore(t, pool, engine)
		ctx := metrics.With(t.Context(), reg)
		factTxOn(t, ctx, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			issue, err := engine.store.Issue(ctx, tx, root.Key)
			if err != nil {
				return err
			}
			s, err := engine.scopeOf(ctx, tx, *issue, task)
			if err != nil {
				return err
			}
			pr, err := engine.scopePullRequest(ctx, tx, s)
			if err != nil {
				return err
			}
			row, err := engine.phaseRowOn(ctx, tx, s.issue, s.walk, s.walk.endingRole(s.at()))
			if err != nil {
				return err
			}
			return engine.transition(ctx, tx, s, trigger, record.TaskPlace{}, row, pr, "")
		})
	}
	move("x", TriggerImplementationReady)
	if waitedAt.IsZero() {
		t.Fatal("the first committed transition did not record the step end")
	}
	assertWaits(t, tasksOf(t, pool, engine, root.Key), "x", stepPlace(2), record.StepWaitAgent)
	timer := time.NewTimer(300 * time.Millisecond)
	defer timer.Stop()
	<-timer.C
	move("y", TriggerTesterPassed)
	if rowID <= 0 || handedAt.Sub(waitedAt) < 300*time.Millisecond {
		t.Fatalf("hand-on row=%d at %v, waited since %v", rowID, handedAt, waitedAt)
	}
	var task string
	if err := pool.QueryRow(context.Background(), "select coalesce(payload->>'planTask', '') from outbox where id=$1", rowID).Scan(&task); err != nil || task != "x" {
		t.Fatalf("hand-on row %d names task %q: %v", rowID, task, err)
	}
}
