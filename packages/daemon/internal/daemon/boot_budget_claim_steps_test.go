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

	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// lockPoll is how often a test of the boot's bounds asks PostgreSQL whether a statement of the
// daemon's waits on a lock the test holds. The moment a wait ends is read as the first poll that
// finds it ended, so the reading is late by up to one poll.
const lockPoll = 50 * time.Millisecond

// testLock is a lock a test holds against the daemon: a transaction on a connection of the test's
// own, never the store's pool, so the daemon's pool keeps every connection it has and the lock
// outlives any context of the daemon's. pid is the backend that holds it, which pg_blocking_pids
// names for a statement that waits on it.
type testLock struct {
	what string
	tx   pgx.Tx
	pid  int
}

// holdLock takes the lock statement takes, in a transaction it leaves open, on a connection opened
// from poolConfig, the parsed configuration of the store's pool, and returns it held. The connection
// runs the pool's AfterConnect, the store's codec rule, as every connection of the store's pool
// does, so a row it writes passes the rule the daemon's writes pass, and it is opened from the
// parsed configuration rather than the DSN, since a plain pgx.Connect would send the DSN's
// pool_max_conns to the server as a setting. It sets idle_in_transaction_session_timeout to 0
// before its begin: the store's pool sets that bound (30 s), and the server would end a
// transaction left idle longer, dropping the lock while the test still means to hold it.
// Everything runs on the test's own context (testwait.Context), never on a call of the daemon's.
// The lock is let go when the test ends, if the test has not let it go itself; what names it in
// the test's messages.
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

// commit lets the lock go by committing its transaction, and answers the server's clock
// (clock_timestamp()) read on that transaction just before the commit: a statement that waited on
// the lock went on no earlier than that, and a statement the daemon began only once it went on
// has a later pg_stat_activity.query_start, which reads the same server's clock.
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

// lockWaiter is a statement of the daemon's that waits on a lock a test holds: its backend, the
// moment the statement began (pg_stat_activity.query_start), its text, and the lock it waits on.
type lockWaiter struct {
	pid   int
	began time.Time
	query string
	lock  *testLock
}

// waiterOn reads the earliest statement that waits on one of locks and whose text is like like (a
// SQL LIKE pattern; "%" for any), and whether there is one. A wait is read from pg_locks
// (lockwaittest.Waiting) and the lock it waits on from pg_blocking_pids, never from the wait
// event, which reads nothing each time the waiter is woken.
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

// stillWaits answers whether w's backend still waits on the lock it waited on.
func (w lockWaiter) stillWaits(ctx context.Context, pool *store.Pool) (bool, error) {
	var waits bool
	err := pool.QueryRow(ctx, "select $1::int = any(pg_blocking_pids($2::int))", w.lock.pid, w.pid).Scan(&waits)
	return waits, err
}

// awaitWaiter waits, asking every lockPoll, for a statement of the daemon's whose text is like like
// to wait on one of locks, and answers it. what names that statement in the test's failure. A
// daemon that returns first fails the test with the error run returned, and so does the test
// binary's deadline (testwait.Context).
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

// letGoWrite is one of the daemon's writes the test held on its lock and then let go: the
// statement that waited, and the server's clock just before the commit that let it go on
// (testLock.commit).
type letGoWrite struct {
	waiter    lockWaiter
	committed time.Time
}

// holdEachWrite holds, for hold, each write of the daemon's that waits on one of locks, one write
// after another in the order the daemon makes them, and then commits the lock that write waits
// on; it answers each write, in that order. It reads which lock a write waits on from the backend
// pg_blocking_pids names, so it needs no order of its own. While it holds a write it watches done:
// a daemon that returns then fails the test with the error run returned, naming the lock whose
// write it held. Just before each commit it checks that the write still waits on that lock; a
// write that does not ended before the test let it go, so the test waits for run's error
// (testwait.ReceiveWithin, as long as a daemon may take to stop, and a minute more) and fails with
// it.
func holdEachWrite(t *testing.T, pool *store.Pool, done <-chan error, logs *syncBuffer, hold time.Duration, locks ...*testLock) []letGoWrite {
	t.Helper()
	ctx := testwait.Context(t)
	pending := slices.Clone(locks)
	var held []letGoWrite
	for len(pending) > 0 {
		w := awaitWaiter(t, pool, done, logs, fmt.Sprintf("a write of the daemon's (%d of %d)", len(held)+1, len(locks)), "%", pending...)
		t.Logf("a statement of the daemon's waits on the lock on %s from %s: %s", w.lock.what, w.began.UTC().Format(time.RFC3339Nano), w.query)
		timer := time.NewTimer(hold)
		select {
		case err := <-done:
			timer.Stop()
			t.Fatalf("run returned %v (a deadline: %t) while the test held the write that waits on the lock on %s, %s after the write began; log:\n%s",
				err, errors.Is(err, context.DeadlineExceeded), w.lock.what, time.Since(w.began), logs)
		case <-timer.C:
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

// requireBeganAfterLetGo fails t unless second's statement began after the test let first go:
// second's start (pg_stat_activity.query_start) after first's commit, as testLock.commit read it
// on the lock's own transaction just before committing. Both moments are the server's clock, so a
// second call that began while the first still waited, the two overlapping, reads as no later
// than that commit.
func requireBeganAfterLetGo(t *testing.T, first, second letGoWrite) {
	t.Helper()
	if !second.waiter.began.After(first.committed) {
		t.Errorf("the second call (on %s) began at %s, no later than the test let the first (on %s) go at %s, both by the server's clock: the two calls overlapped, so one budget could have covered both",
			second.waiter.lock.what, second.waiter.began.UTC().Format(time.RFC3339Nano), first.waiter.lock.what, first.committed.UTC().Format(time.RFC3339Nano))
	}
}

// awaitStarted waits for the daemon to log `legion daemon started`. A daemon that returns first
// fails the test with the error run returned, and so does the test binary's deadline.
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

// openTestStore is a store of the test's own over cfg's database, closed when the test ends.
func openTestStore(t *testing.T, cfg config.Config) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	return st
}

// claimProjectOf is cfg's project as a claim token spells it (claim.ProjectToken).
func claimProjectOf(t *testing.T, cfg config.Config) string {
	t.Helper()
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	return project
}

// seedUnfinishedLaunches stores one claim of cfg's project on each of issues, all on one tree, each
// idle with no process recorded, a live state a daemon wrote with no process behind it
// (supervise.Claim.UnfinishedLaunch), with a role prompt to relaunch it with
// (TestRunStopsInsideAPodGraceWhileItRelaunchesAnUnfinishedLaunch's claim). The boot's restore
// repairs each back to launching and writes it (supervisor.restore's PutClaim), one claim after
// another; a claim stored launching it leaves as it is, with no write. It answers the claims'
// tokens, in the order of issues.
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
			LaunchFrom: supervise.LaunchFrom{Origin: "automatic"},
		})
		writePrompt(t, cfg, token)
		tokens[i] = token
	}
	return tokens
}

// holdClaimRows holds a row lock (`for update`) on each claim of tokens, each on a connection of
// its own (holdLock), so the boot's write of each claim waits on it.
func holdClaimRows(t *testing.T, poolConfig *pgxpool.Config, tokens ...claim.Token) []*testLock {
	t.Helper()
	locks := make([]*testLock, len(tokens))
	for i, token := range tokens {
		locks[i] = holdLock(t, poolConfig, "the claim "+string(token), "select 1 from claims where token = $1 for update", string(token))
	}
	return locks
}

// No fixed budget covers the boot's claim steps, nor one of them that loops over the claims: each
// call has a bound of its own. The boot's restore writes two claims it repairs, one after the
// other (supervisor.restore's PutClaim), and the test holds each write on a row lock of its own for
// three fifths of bootTimeout (18 s) before it lets it go, so each write stays well inside its own
// bound, the production one (bootCallBound, 28 s), and the two together outlast one budget of
// bootTimeout. The daemon still starts, and stops cleanly.
//
// The test reads which claim a write waits on from the transaction pg_blocking_pids names, so it
// needs no order of the claims. It requires the second write to have begun only after the test let
// the first go, both moments read off the server's clock (requireBeganAfterLetGo): with
// holdEachWrite's check that each still waited on its lock just before the test let it go, that
// proves the two writes ran one after the other and each waited the whole hold, more than
// bootTimeout together, by what the test read, not by how long it slept.
//
// The control: starting derived from one budget of bootTimeout (bootBudget). The second write
// meets that budget's deadline at about 30 s while the test still holds its lock, the restore
// returns that write's error, and the test fails with run's error, which names the second claim
// (`put claim <token>: …`) and is a deadline.
func TestBootBudgetClaimStepsLongerThanOneBoundTogetherStillStart(t *testing.T) {
	// Not parallel: it holds each of two writes 18 s inside its own bound of 28 s, a margin of real
	// time that the load of the package's parallel tests could take.
	cfg := testConfig(t)
	tokens := seedUnfinishedLaunches(t, cfg, "LEGION-2", "LEGION-3")
	st := openTestStore(t, cfg)
	locks := holdClaimRows(t, st.Pool().Config(), tokens...)

	cancel, done, logs := runLogging(t, cfg, fakeRuntime(fake.NewRuntime(), &built{}))
	hold := bootTimeout * 3 / 5
	writes := holdEachWrite(t, st.Pool(), done, logs, hold, locks...)
	awaitStarted(t, done, logs)

	requireBeganAfterLetGo(t, writes[0], writes[1])
	stopRun(t, cancel, done, logs, stopHangGuard(stopBudget))
}
