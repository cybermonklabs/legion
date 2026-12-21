package workflowcore_test

import (
	"context"
	"fmt"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/record"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// Checking a different connection while the real carrier runs distinguishes
// an advisory lock held by this fact from a successful reentrant lock on the
// same connection. The real engine still writes the outbox row afterward.
type factLockCheckingEngine struct {
	workflowcore.Engine
	pool *pgxpool.Pool
	seen atomic.Int32
}

func (c *factLockCheckingEngine) Enqueue(ctx context.Context, tx pgx.Tx, issue string, payload record.OutboxPayload) error {
	other, err := c.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = other.Rollback(context.Background()) }()
	var acquired bool
	if err := other.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtext('legion.apply_fact'))`).Scan(&acquired); err != nil {
		return err
	}
	if acquired {
		return fmt.Errorf("the composed carrier did not hold the intake fact lock")
	}
	c.seen.Add(1)
	return c.Engine.Enqueue(ctx, tx, issue, payload)
}

// A direct composed apply must take the same fact lock as intake before it
// takes the project and issue locks; otherwise a later run-end callback can
// deadlock against an intake fact that took the locks in the reverse order.
func TestDirectComposedApplyTakesTheIntakeFactLock(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	records := record.NewStore()
	flow := &factLockCheckingEngine{Engine: engine.New(records, engine.Config{Project: "LEGION", Clock: func() time.Time { return epoch }}, slog.New(slog.DiscardHandler), workflowtest.Core), pool: r.pool}
	runner := workflowcore.Runner(r.facts, workflowcore.New(records, flow)).WithClock(r.clock)
	if _, err := runner.Apply(t.Context(), issueKey, report.Key, workflowcore.Event(issueKey, workflow.NewReport(0, report))); err != nil {
		t.Fatal(err)
	}
	if flow.seen.Load() == 0 {
		t.Fatal("no real outbox carrier ran; the lock check was not exercised")
	}
}
