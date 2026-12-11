package workflow

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestWorkflowStepClockUsesCompletedPhase(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	root := stepRoot(t, pool, phase.Planning)
	var issue, role, ended string
	onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, current record.Issue) error {
		ctx = metrics.WithStepEnded(ctx, func(i, r, p string, _ time.Time) { issue, role, ended = i, r, p })
		s, err := firstScope(ctx, tx, engine, current)
		if err != nil {
			return err
		}
		return engine.transition(ctx, tx, s, TriggerPlannerCompleted, record.TaskPlace{}, record.PhaseRow{}, nil, "")
	})
	if issue != root.Key || role != "implementer" || ended != "planning" {
		t.Fatalf("clock entry = (%q, %q, %q), want (%q, implementer, planning)", issue, role, ended, root.Key)
	}
}

type stepClockWakeStore struct {
	record.Store
	wake func()
}

func (s stepClockWakeStore) EnqueueStart(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
	if err := s.Store.EnqueueStart(ctx, tx, row); err != nil {
		return err
	}
	store.OnCommit(ctx, s.wake)
	return nil
}

func TestWorkflowStepClockPrecedesStartWake(t *testing.T) {
	pool := migratedPool(t)
	engine := stepEngine(nil)
	root := stepRoot(t, pool, phase.Planning)
	var order []string
	engine.store = stepClockWakeStore{Store: engine.store, wake: func() { order = append(order, "wake") }}
	onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, current record.Issue) error {
		ctx = metrics.WithStepEnded(ctx, func(string, string, string, time.Time) { order = append(order, "clock") })
		s, err := firstScope(ctx, tx, engine, current)
		if err != nil {
			return err
		}
		return engine.transition(ctx, tx, s, TriggerPlannerCompleted, record.TaskPlace{}, record.PhaseRow{}, nil, "")
	})
	if !slices.Equal(order, []string{"clock", "wake"}) {
		t.Fatalf("commit hooks = %v, want [clock wake]", order)
	}
}

func TestWorkflowStepClockDoesNotRecordRollback(t *testing.T) {
	pool := migratedPool(t)
	engine := stepEngine(nil)
	root := stepRoot(t, pool, phase.Planning)
	bootBefore(t, pool, engine)
	fired := false
	ctx := metrics.WithStepEnded(context.Background(), func(string, string, string, time.Time) { fired = true })
	abort := errors.New("abort the transition")
	err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		ctx = engine.OpenFact(ctx)
		issue, err := engine.store.Issue(ctx, tx, root.Key)
		if err != nil {
			return err
		}
		s, err := firstScope(ctx, tx, engine, *issue)
		if err != nil {
			return err
		}
		if err := engine.transition(ctx, tx, s, TriggerPlannerCompleted, record.TaskPlace{}, record.PhaseRow{}, nil, ""); err != nil {
			return err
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
