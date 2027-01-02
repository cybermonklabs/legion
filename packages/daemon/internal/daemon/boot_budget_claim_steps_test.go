package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
)

const lockPoll = 50 * time.Millisecond

type testLock struct {
	what string
	tx   pgx.Tx
	pid  int
}

func holdLock(t *testing.T, poolConfig *pgxpool.Config, what, statement string, args ...any) *testLock {
	t.Helper()
	ctx := testwait.Context(t)
	conn, err := pgx.ConnectConfig(ctx, poolConfig.ConnConfig.Copy())
	if err != nil {
		t.Fatalf("open the connection that holds the lock on %s: %v", what, err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if after := poolConfig.AfterConnect; after != nil {
		if err := after(ctx, conn); err != nil {
			t.Fatalf("run the pool's AfterConnect on the connection that holds the lock on %s: %v", what, err)
		}
	}
	if _, err := conn.Exec(ctx, "set idle_in_transaction_session_timeout = 0"); err != nil {
		t.Fatalf("let the connection that holds the lock on %s idle in its transaction: %v", what, err)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the lock on %s: %v", what, err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(ctx, statement, args...); err != nil {
		t.Fatalf("take the lock on %s: %v", what, err)
	}
	l := &testLock{what: what, tx: tx}
	if err := tx.QueryRow(ctx, "select pg_backend_pid()").Scan(&l.pid); err != nil {
		t.Fatalf("read the backend that holds the lock on %s: %v", what, err)
	}
	return l
}

func (l *testLock) commit(t *testing.T) time.Time {
	t.Helper()
	ctx := testwait.Context(t)
	var at time.Time
	if err := l.tx.QueryRow(ctx, "select clock_timestamp()").Scan(&at); err != nil {
		t.Fatalf("read the server's clock just before letting the lock on %s go: %v", l.what, err)
	}
	if err := l.tx.Commit(ctx); err != nil {
		t.Fatalf("let the lock on %s go: %v", l.what, err)
	}
	return at
}

type lockWaiter struct {
	pid   int
	began time.Time
	query string
	lock  *testLock
}

func waiterOn(ctx context.Context, pool *store.Pool, like string, locks ...*testLock) (lockWaiter, bool, error) {
	holders := make([]int32, len(locks))
	for i, l := range locks {
		holders[i] = int32(l.pid)
	}
	rows, err := pool.Query(ctx, `select pid, query_start, query, pg_blocking_pids(pid) from pg_stat_activity
		where datname = current_database() and `+lockwaittest.Waiting+` and pg_blocking_pids(pid) && $1::int[] and query like $2
		order by query_start`, holders, like)
	if err != nil {
		return lockWaiter{}, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var w lockWaiter
		var blockers []int32
		if err := rows.Scan(&w.pid, &w.began, &w.query, &blockers); err != nil {
			return lockWaiter{}, false, err
		}
		for _, l := range locks {
			if slices.Contains(blockers, int32(l.pid)) {
				w.lock = l
				return w, true, nil
			}
		}
	}
	return lockWaiter{}, false, rows.Err()
}

func (w lockWaiter) stillWaits(ctx context.Context, pool *store.Pool) (bool, error) {
	var waits bool
	err := pool.QueryRow(ctx, "select $1::int = any(pg_blocking_pids($2::int))", w.lock.pid, w.pid).Scan(&waits)
	return waits, err
}

func awaitWaiter(t *testing.T, pool *store.Pool, done <-chan error, logs *syncBuffer, what, like string, locks ...*testLock) lockWaiter {
	t.Helper()
	ctx := testwait.Context(t)
	tick := time.NewTicker(lockPoll)
	defer tick.Stop()
	for {
		w, ok, err := waiterOn(ctx, pool, like, locks...)
		if err != nil && ctx.Err() == nil {
			t.Fatalf("read whether %s waits on the test's lock: %v", what, err)
		}
		if ok {
			return w
		}
		select {
		case err := <-done:
			t.Fatalf("run returned %v before %s waited on the test's lock; log:\n%s", err, what, logs)
		case <-ctx.Done():
			t.Fatalf("%s never waited on the test's lock; log:\n%s", what, logs)
		case <-tick.C:
		}
	}
}

type letGoWrite struct {
	waiter    lockWaiter
	committed time.Time
}

func holdEachWrite(t *testing.T, pool *store.Pool, done <-chan error, logs *syncBuffer, clock *clocktest.Fake, bound, hold time.Duration, locks ...*testLock) []letGoWrite {
	t.Helper()
	ctx := testwait.Context(t)
	pending := slices.Clone(locks)
	var held []letGoWrite
	for len(pending) > 0 {
		w := awaitWaiter(t, pool, done, logs, fmt.Sprintf("a write of the daemon's (%d of %d)", len(held)+1, len(locks)), "%", pending...)
		t.Logf("a statement of the daemon's waits on the lock on %s from %s: %s", w.lock.what, w.began.UTC().Format(time.RFC3339Nano), w.query)
		requireBootTimers(t, clock, clock.Now().Add(bound))
		clock.Advance(hold)
		select {
		case err := <-done:
			t.Fatalf("run returned %v (a deadline: %t) while the test held the write that waits on the lock on %s; log:\n%s",
				err, errors.Is(err, context.DeadlineExceeded), w.lock.what, logs)
		default:
		}
		waits, err := w.stillWaits(ctx, pool)
		if err != nil {
			t.Fatalf("read whether the write still waits on the lock on %s: %v", w.lock.what, err)
		}
		if !waits {
			err := testwait.ReceiveWithin(t, stopHangGuard(stopBudget), "run's return",
				"the write that waited on the lock on "+w.lock.what+" ended before the test let it go, and the daemon did not return", done)
			t.Fatalf("the write that waited on the lock on %s ended %s after it began, before the test let it go: run returned %v (a deadline: %t); log:\n%s",
				w.lock.what, time.Since(w.began), err, errors.Is(err, context.DeadlineExceeded), logs)
		}
		held = append(held, letGoWrite{waiter: w, committed: w.lock.commit(t)})
		i := slices.Index(pending, w.lock)
		pending = slices.Delete(pending, i, i+1)
	}
	return held
}

func requireBeganAfterLetGo(t *testing.T, first, second letGoWrite) {
	t.Helper()
	if !second.waiter.began.After(first.committed) {
		t.Errorf("the second call (on %s) began at %s, no later than the test let the first (on %s) go at %s, both by the server's clock: the two calls overlapped, so one budget could have covered both",
			second.waiter.lock.what, second.waiter.began.UTC().Format(time.RFC3339Nano), first.waiter.lock.what, first.committed.UTC().Format(time.RFC3339Nano))
	}
}

func awaitStarted(t *testing.T, done <-chan error, logs *syncBuffer) {
	t.Helper()
	ctx := testwait.Context(t)
	tick := time.NewTicker(testwait.Poll)
	defer tick.Stop()
	for logLine(logs.String(), "legion daemon started") == "" {
		select {
		case err := <-done:
			t.Fatalf("run returned %v (a deadline: %t) before the daemon said it started; log:\n%s", err, errors.Is(err, context.DeadlineExceeded), logs)
		case <-ctx.Done():
			t.Fatalf("the daemon never said it started; log:\n%s", logs)
		case <-tick.C:
		}
	}
}

func openTestStore(t *testing.T, cfg config.Config) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	return st
}

func claimProjectOf(t *testing.T, cfg config.Config) string {
	t.Helper()
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	return project
}

func seedUnfinishedLaunches(t *testing.T, cfg config.Config, issues ...string) []claim.Token {
	t.Helper()
	project := claimProjectOf(t, cfg)
	mint := projectTokens(t, project)
	tokens := make([]claim.Token, len(issues))
	for i, issue := range issues {
		token := mint(issue, claim.RoleReviewer)
		putClaim(t, cfg, supervise.Claim{
			Token: token, Project: project, Tree: "LEGION-1", Issue: issue, Role: claim.RoleReviewer,
			Generation: 1, State: supervise.StateIdle, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
		})
		writePrompt(t, cfg, token)
		tokens[i] = token
	}
	return tokens
}

func holdClaimRows(t *testing.T, poolConfig *pgxpool.Config, tokens ...claim.Token) []*testLock {
	t.Helper()
	locks := make([]*testLock, len(tokens))
	for i, token := range tokens {
		locks[i] = holdLock(t, poolConfig, "the claim "+string(token), "select 1 from claims where token = $1 for update", string(token))
	}
	return locks
}
