package workflowcore_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const gateProbeBound = 10 * time.Second

type gateCheckingEngine struct {
	workflowcore.Engine
	pool  *pgxpool.Pool
	facts *store.Pool
	seen  atomic.Int32
}

func (c *gateCheckingEngine) Enqueue(ctx context.Context, tx pgx.Tx, issue string, payload record.OutboxPayload) error {
	other, err := c.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = other.Rollback(context.Background()) }()
	var barrier, factLock bool
	if err := other.QueryRow(ctx, `select pg_try_advisory_xact_lock_shared(1208004, hashtext($1)), pg_try_advisory_xact_lock(hashtext('legion.apply_fact'))`,
		testpg.Project).Scan(&barrier, &factLock); err != nil {
		return err
	}
	if barrier || factLock {
		return fmt.Errorf("while the composed carrier ran another connection took the barrier shared (%t) or legion.apply_fact (%t), want neither: the apply holds the barrier exclusive", barrier, factLock)
	}
	probe, stop := context.WithCancel(ctx)
	defer stop()
	answered := make(chan error, 1)
	go func() {
		release, err := c.facts.FactGate(probe, false)
		if err == nil {
			release()
		}
		answered <- err
	}()
	var early error
	passed := false
	waited := testwait.Holds(gateProbeBound, time.Millisecond, func() bool {
		select {
		case early = <-answered:
			passed = true
			return true
		default:
			return c.facts.FactGateWaiting() > 0
		}
	})
	if !waited || passed {
		return fmt.Errorf("a shared request of the pool's fact gate did not wait while the composed carrier ran (it answered %v), want it held back: the apply holds the gate exclusive", early)
	}
	stop()
	if err := <-answered; !errors.Is(err, context.Canceled) {
		return fmt.Errorf("the held-back shared request of the pool's fact gate answered %v once its wait was cancelled, want context.Canceled", err)
	}
	c.seen.Add(1)
	return c.Engine.Enqueue(ctx, tx, issue, payload)
}

// A direct composed apply, outside any fact, waits in the pool's fact gate and takes the project
// barrier exclusive before it takes the project and issue locks, as every writer of the workflow's
// tables does (store.TransactScoped): otherwise a later run-end callback can deadlock against a
// fact that took the locks in the reverse order, and nothing keeps it from writing beside a fact.
func TestADirectComposedApplyHoldsTheFactGateAndTheExclusiveBarrier(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	records := record.NewStore()
	flow := &gateCheckingEngine{Engine: engine.New(records, engine.Config{Project: "LEGION", Clock: func() time.Time { return epoch }}, slog.New(slog.DiscardHandler), workflowtest.Core),
		pool: r.pool, facts: r.facts}
	runner := workflowcore.Runner(r.facts, workflowcore.New(records, flow)).WithClock(r.clock)
	if _, err := runner.Apply(t.Context(), issueKey, report.Key, workflowcore.Event(issueKey, workflow.NewReport(0, report))); err != nil {
		t.Fatal(err)
	}
	if flow.seen.Load() == 0 {
		t.Fatal("no real outbox carrier ran; the gate and the barrier were not checked")
	}
}

// A composed apply in a transaction store.TransactScoped did not open, which waited in no fact gate,
// is refused before it sends anything (treelock.ErrNotRunner), so even a caller that commits that
// transaction writes nothing of the apply.
func TestAComposedApplyInAPlainTransactionIsRefusedWithNothingWritten(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	records := record.NewStore()
	flow := engine.New(records, engine.Config{Project: "LEGION", Clock: func() time.Time { return epoch }}, slog.New(slog.DiscardHandler), workflowtest.Core)
	runner := workflowcore.Runner(r.facts, workflowcore.New(records, flow)).WithClock(r.clock)
	before := outboxCount(t, r.pool)
	var refusal error
	if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), r.facts, func(ctx context.Context, tx pgx.Tx) error {
		_, refusal = runner.ApplyIn(ctx, tx, issueKey, report.Key, workflowcore.Event(issueKey, workflow.NewReport(0, report)))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(refusal, treelock.ErrNotRunner) {
		t.Fatalf("the apply in a plain transaction answered %v, want treelock.ErrNotRunner", refusal)
	}
	var events, subjects int
	if err := r.pool.QueryRow(t.Context(), `select (select count(*) from core_events where key = $1), (select count(*) from core_subjects where subject = $2)`,
		report.Key, issueKey).Scan(&events, &subjects); err != nil {
		t.Fatal(err)
	}
	if after := outboxCount(t, r.pool); events != 0 || subjects != 0 || after != before {
		t.Fatalf("after the refused apply committed, core_events holds %d rows of its key, core_subjects %d of its issue and the outbox %d rows (%d before), want nothing written",
			events, subjects, after, before)
	}
}

func outboxCount(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
