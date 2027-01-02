package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

const notKeptLine = "workflow: a launch's model totals were not kept"

// authenticatedConn is the connection of the launch it reads, so a covering read of it is kept for the steps that await it.
type authenticatedConn struct {
	totalsConn
	generation uint64
}

func (c authenticatedConn) Generation() uint64 { return c.generation }

// heldLaunchRow is a transaction outside the daemon's pool that holds the lock of one launch's row.
type heldLaunchRow struct {
	raw *pgxpool.Pool
	tx  pgx.Tx
	pid int32
}

func holdLaunchRow(t *testing.T, raw *pgxpool.Pool, key record.LaunchKey) *heldLaunchRow {
	t.Helper()
	ctx := t.Context()
	if _, err := raw.Exec(ctx, `insert into claim_launches (claim, generation) values ($1, $2) on conflict do nothing`,
		string(key.Claim), int64(key.Generation)); err != nil {
		t.Fatalf("keep the row of %s at %d: %v", key.Claim, key.Generation, err)
	}
	tx, err := raw.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the row of %s: %v", key.Claim, err)
	}
	held := &heldLaunchRow{raw: raw, tx: tx}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if err := tx.QueryRow(ctx, `select pg_backend_pid() from claim_launches where claim = $1 and generation = $2 for update`,
		string(key.Claim), int64(key.Generation)).Scan(&held.pid); err != nil {
		t.Fatalf("lock the row of %s at %d: %v", key.Claim, key.Generation, err)
	}
	return held
}

func (h *heldLaunchRow) waitBehind(t *testing.T, what string) {
	t.Helper()
	testwait.Eventually(t, what, func() bool {
		var blocked bool
		if err := h.raw.QueryRow(t.Context(), `select exists (select from pg_stat_activity where $1::int = any(pg_blocking_pids(pid)))`,
			h.pid).Scan(&blocked); err != nil {
			t.Fatalf("read whether a backend waits on backend %d: %v", h.pid, err)
		}
		return blocked
	})
}

func (h *heldLaunchRow) release(t *testing.T) {
	t.Helper()
	if err := h.tx.Rollback(t.Context()); err != nil {
		t.Fatalf("release the held launch row: %v", err)
	}
}

func newestRead(t *testing.T, raw *pgxpool.Pool, key record.LaunchKey) (uint64, bool) {
	t.Helper()
	var read *int64
	err := raw.QueryRow(t.Context(), `select (newest->'totals'->>'read')::bigint from claim_launches where claim = $1 and generation = $2`,
		string(key.Claim), int64(key.Generation)).Scan(&read)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && read == nil {
		return 0, false
	}
	if err != nil {
		t.Fatalf("read the newest totals of %s at %d: %v", key.Claim, key.Generation, err)
	}
	return uint64(*read), true
}

func coveringTotals(read uint64) runtime.LaunchTotals {
	now := time.Now()
	return runtime.LaunchTotals{Generation: 2, Totals: shimwire.Totals{Read: read}, StableSince: now.Add(-time.Hour), ObservedAt: now}
}

// keepInTheProject gives the walk a pool of the test project on a database of its own, and returns the raw pool of
// that database for the writes and reads the test makes outside the daemon's pool.
func (walk *totalsWalk) keepInTheProject() *pgxpool.Pool {
	walk.t.Helper()
	raw := testpg.ClonePool(walk.t, "legion_sample_test")
	pool := store.NewPool(raw)
	pool.UseProject(testpg.Project)
	walk.w.pool = pool
	walk.sup.ctx = walk.t.Context()
	return raw
}

func TestAFactsModelStatisticsWritesRunSideBySide(t *testing.T) {
	t.Parallel()
	t.Run("a launch's read is kept while another launch's write of the same fact waits on a row", func(t *testing.T) {
		t.Parallel()
		planner := record.LaunchKey{Claim: totalsPlanner, Generation: 2}
		architect := record.LaunchKey{Claim: totalsArchitect, Generation: 2}
		walk := newTotalsWalk(t, func(context.Context) (runtime.LaunchTotals, error) {
			return runtime.LaunchTotals{Generation: 2, Totals: shimwire.Totals{Read: 3}}, nil
		})
		raw := walk.keepInTheProject()
		held := holdLaunchRow(t, raw, planner)
		answer := make(chan struct{})
		walk.agent(totalsArchitect, supervise.StateReady, nil)
		walk.conns[totalsArchitect] = authenticatedConn{generation: 2, totalsConn: totalsConn{Conn: fake.NewConn(),
			read: func(ctx context.Context) (runtime.LaunchTotals, error) {
				select {
				case <-answer:
					return coveringTotals(5), nil
				case <-ctx.Done():
					return runtime.LaunchTotals{}, context.Cause(ctx)
				}
			}}}
		done := make(chan struct{}, 1)
		walk.w.totalsRead = func([]claim.Token, workflow.FactReads) { done <- struct{}{} }
		sample := walk.w.collectFactTotals("LEGION-209", func(context.Context) ([]claim.Token, error) {
			return []claim.Token{totalsPlanner, totalsArchitect}, nil
		})
		held.waitBehind(t, "the planner's read to wait on its held launch row while it is kept")
		kept := make(chan *record.LaunchRead, 1)
		sample.AfterRead(architect, func(_ context.Context, read *record.LaunchRead) { kept <- read })
		close(answer)
		if got := testwait.Receive(t, "the architect's covering read once the fact kept it", kept); got == nil || got.Totals.Read != 5 {
			t.Fatalf("the architect's step received %+v, want the covering read numbered 5", got)
		}
		if read, ok := newestRead(t, raw, architect); !ok || read != 5 {
			t.Fatalf("the architect's launch row holds the newest read %d (present %t) while the planner's write waits, want 5: not kept: %v",
				read, ok, linesOf(t, walk.logs, notKeptLine))
		}
		held.release(t)
		testwait.Receive(t, "the fact's read of both launches", done)
		if read, ok := newestRead(t, raw, planner); !ok || read != 3 {
			t.Fatalf("the planner's launch row holds the newest read %d (present %t), want 3", read, ok)
		}
		if lines := linesOf(t, walk.logs, notKeptLine); len(lines) != 0 {
			t.Fatalf("the fact logged %v, want every launch's totals kept", lines)
		}
	})
	t.Run("a step's write runs while another step's write after the same read waits on a row", func(t *testing.T) {
		t.Parallel()
		planner := record.LaunchKey{Claim: totalsPlanner, Generation: 2}
		walk := newTotalsWalk(t, func(context.Context) (runtime.LaunchTotals, error) { return coveringTotals(3), nil })
		raw := walk.keepInTheProject()
		done := make(chan struct{}, 1)
		walk.w.totalsRead = func([]claim.Token, workflow.FactReads) { done <- struct{}{} }
		sample := walk.w.collectFactTotals("LEGION-209", func(context.Context) ([]claim.Token, error) {
			return []claim.Token{totalsPlanner}, nil
		})
		testwait.Receive(t, "the fact's read of the planner", done)
		held := holdLaunchRow(t, raw, planner)
		first, second := make(chan error, 1), make(chan error, 1)
		sample.AfterRead(planner, func(ctx context.Context, _ *record.LaunchRead) {
			first <- store.Transact(ctx, walk.w.pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `update claim_launches set final = null where claim = $1 and generation = $2`,
					string(planner.Claim), int64(planner.Generation))
				return err
			})
		})
		held.waitBehind(t, "the first step's write to wait on the held launch row")
		sample.AfterRead(planner, func(ctx context.Context, read *record.LaunchRead) {
			second <- store.Transact(ctx, walk.w.pool, func(ctx context.Context, tx pgx.Tx) error {
				return record.KeepLaunchRead(ctx, tx, record.LaunchKey{Claim: totalsArchitect, Generation: 2}, *read, "")
			})
		})
		if err := testwait.Receive(t, "the second step's write", second); err != nil {
			t.Fatalf("the second step's write failed while the first waits: %v", err)
		}
		held.release(t)
		if err := testwait.Receive(t, "the first step's write", first); err != nil {
			t.Fatalf("the first step's write failed: %v", err)
		}
	})
}
