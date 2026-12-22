package workflowcore_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// gateProbeBound is how long the carrier's probe waits for a shared request of the pool's fact gate
// to show as waiting, a bound on the scheduler, not a wait the test needs to pass.
const gateProbeBound = 10 * time.Second

type coreProjectLockObserver struct {
	*metrics.Registry
	holds atomic.Int32
}

func (o *coreProjectLockObserver) LockHeld(label string, held time.Duration) {
	if label == "core_project" {
		o.holds.Add(1)
	}
	o.Registry.LockHeld(label, held)
}

func (o *coreProjectLockObserver) sample(t *testing.T, family string) float64 {
	t.Helper()
	response := httptest.NewRecorder()
	o.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
	prefix := family + `{lock="core_project",project="` + o.Project() + `"} `
	for line := range strings.SplitSeq(response.Body.String(), "\n") {
		if value, ok := strings.CutPrefix(line, prefix); ok {
			n, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatalf("parse %s sample: %v", prefix, err)
			}
			return n
		}
	}
	t.Fatalf("missing %s sample", prefix)
	return 0
}

func TestEachLockRecordsWaitAndHold(t *testing.T) {
	// The real runner takes the project barrier, so do not overlap the timing cases.
	t.Run("core_project", func(t *testing.T) {
		rollback := errors.New("roll back after applying the report")
		for _, end := range []struct {
			name string
			err  error
		}{{"commit", nil}, {"rollback", rollback}} {
			t.Run(end.name, func(t *testing.T) {
				testCoreProjectLockWaitAndHold(t, end.err)
			})
		}
	})
}

func testCoreProjectLockWaitAndHold(t *testing.T, endErr error) {
	t.Helper()
	const project = "LEGION"
	r, report := planned(t)
	obs := &coreProjectLockObserver{Registry: metrics.New(project, metrics.BuildInfo{}, metrics.Sets{})}
	r.facts = store.NewPool(r.pool, pg.WithLockObserver(obs))
	r.facts.UseProject(project)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	// Seed outside the holder so LockComposition reaches its row-locking read, not its insert.
	if _, err := r.pool.Exec(ctx, `insert into core_obligation_tables (core, project, state)
		values ($1, $2, '{"Table":{"LastEffect":0}}') on conflict (core, project) do nothing`, workflowcore.Name, project); err != nil {
		t.Fatal(err)
	}
	holder, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	var now int64
	if err := holder.QueryRow(ctx, `select now from core_obligation_tables where core = $1 and project = $2 for update`,
		workflowcore.Name, project).Scan(&now); err != nil {
		t.Fatal(err)
	}
	holderPID := int32(holder.Conn().PgConn().PID())
	applying := make(chan int32, 1)
	applied := make(chan struct{})
	finish := make(chan struct{})
	done := make(chan error, 1)
	runner := r.runner()
	event := workflowcore.Event(issueKey, workflow.NewReport(0, report))
	go func() {
		done <- store.TransactScoped(ctx, r.facts, "apply a report for timing", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			applying <- int32(tx.Conn().PgConn().PID())
			first, err := runner.ApplyIn(ctx, tx, issueKey, report.Key, event)
			if err != nil {
				return err
			}
			if !first.Spent || first.Repeat {
				return fmt.Errorf("first apply: spent=%v repeat=%v, want a newly spent report", first.Spent, first.Repeat)
			}
			// The real apply checks for a repeat after it takes the project row. Both calls
			// therefore reach the same row lock, but the transaction must record one take.
			again, err := runner.ApplyIn(ctx, tx, issueKey, report.Key, event)
			if err != nil {
				return err
			}
			if !again.Repeat || again.At != first.At {
				return fmt.Errorf("second apply: repeat=%v time=%d, want a repeat of the first apply at %d", again.Repeat, again.At, first.At)
			}
			close(applied)
			select {
			case <-finish:
				return endErr
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	var waiterPID int32
	select {
	case waiterPID = <-applying:
	case err := <-done:
		t.Fatalf("transaction returned before applying: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	blocked := func() bool {
		var waiting bool
		// PostgreSQL can report the tuple wait as a transaction ID wait. Match the
		// actual blocker and the apply's FOR UPDATE relation lock in this database.
		if err := holder.QueryRow(ctx, `select $1::int = any(pg_blocking_pids($2::int)) and exists (
			select from pg_locks where pid = $2 and granted and locktype = 'relation'
			and database = (select oid from pg_database where datname = current_database())
			and relation = 'core_obligation_tables'::regclass and mode = 'RowShareLock')`,
			holderPID, waiterPID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	}
	testwait.WithinPolling(t, testpg.BarrierWaitBound, testwait.Poll, "the apply to wait on the project row", func() bool {
		select {
		case <-applied:
			t.Fatal("the apply finished while the project row was still locked")
		case err := <-done:
			t.Fatalf("transaction returned before waiting on the project row: %v", err)
		default:
		}
		return blocked()
	})
	const waitFamily = "legion_lock_wait_seconds_total"
	const takesFamily = "legion_lock_takes_total"
	obs.SampleLockWaits()
	first := obs.sample(t, waitFamily)
	const extraWait = 300 * time.Millisecond
	time.Sleep(extraWait)
	if !blocked() {
		t.Fatalf("backend %d no longer waits on the project row held by backend %d", waiterPID, holderPID)
	}
	obs.SampleLockWaits()
	second := obs.sample(t, waitFamily)
	if second-first < extraWait.Seconds() {
		t.Fatalf("core_project wait grew from %g to %g seconds while blocked, want at least %s of growth", first, second, extraWait)
	}
	if takes, holds := obs.sample(t, takesFamily), obs.holds.Load(); takes != 0 || holds != 0 {
		t.Fatalf("blocked: takes=%g ended holds=%d, want neither", takes, holds)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-applied:
	case err := <-done:
		t.Fatalf("apply after releasing the project row: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if wait, takes, holds := obs.sample(t, waitFamily), obs.sample(t, takesFamily), obs.holds.Load(); wait < second || takes != 1 || holds != 0 {
		t.Fatalf("open after re-entry: wait=%g takes=%g ended holds=%d, want wait >= %g, one take and no ended hold", wait, takes, holds, second)
	}
	close(finish)
	select {
	case err := <-done:
		if !errors.Is(err, endErr) {
			t.Fatalf("ending the transaction: %v, want %v", err, endErr)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if takes, holds := obs.sample(t, takesFamily), obs.holds.Load(); takes != 1 || holds != 1 {
		t.Fatalf("ended: takes=%g ended holds=%d, want one each", takes, holds)
	}
	if held := obs.sample(t, "legion_lock_hold_seconds_total"); held <= 0 {
		t.Fatalf("ended: held seconds=%g, want a positive hold duration", held)
	}
	want := 1
	if endErr != nil {
		want = 0
	}
	if n := r.count(`select count(*) from core_events where core = $1 and subject = $2 and key = $3`, workflowcore.Name, issueKey, report.Key); n != want {
		t.Fatalf("committed reports = %d, want %d", n, want)
	}
}

// gateCheckingEngine checks, while the real carrier runs, what the apply holds, from outside it: a
// connection of its own is refused the project barrier shared and legion.apply_fact, the key every
// exclusive holder takes after the barrier, which tells a lock the apply holds from a reentrant
// take on the apply's own connection; and a shared request of the pool's fact gate waits. The real
// engine still writes the outbox row afterward.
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

// outboxCount is how many rows the outbox holds.
func outboxCount(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
