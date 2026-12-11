package pg

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/poolguard"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	commitMatch      = "insert into commit_probe"
	lostReplyCommitted = "store: a commit's reply was lost; the store says the transaction committed"
	lostReplyUnknown = "store: a commit's reply was lost and the store cannot say whether it landed; its commit hooks wait until it can"
	unknownCommitted = "store: a transaction whose outcome was unknown committed; its commit hooks run now"
	unknownAborted   = "store: a transaction whose outcome was unknown did not commit; its commit hooks are dropped"
)

type testPool struct{ *Pool }

func NewPool(raw *pgxpool.Pool) *testPool { return &testPool{Wrap(raw)} }
func (p *testPool) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	return p.BeginRaw(ctx, options)
}
func (p *testPool) PG() *Pool { return p.Pool }
func Transact(ctx context.Context, pool BeginPool, write func(context.Context, pgx.Tx) error) error {
	return TransactRaw(ctx, pool, pgx.TxOptions{}, write)
}

func insertProbe(ctx context.Context, tx pgx.Tx, id int) (string, error) {
	if _, err := tx.Exec(ctx, "insert into commit_probe values ($1)", id); err != nil {
		return "", err
	}
	var xid string
	err := tx.QueryRow(ctx, "select pg_current_xact_id()::text").Scan(&xid)
	return xid, err
}

type commitRig struct {
	pool     *testPool
	observer *pgxpool.Pool
	fault    *testdb.CommitFault
	hooks    atomic.Int32
}

func newCommitRig(t *testing.T) *commitRig {
	t.Helper()
	ctx := context.Background()
	dsn := testdb.Database(t, "legion_pg_commit_test")
	observer, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(observer.Close)
	if _, err := observer.Exec(ctx, "create table commit_probe (id int primary key)"); err != nil {
		t.Fatal(err)
	}
	proxied, fault := testdb.CommitFaults(t, dsn)
	raw, err := pgxpool.New(ctx, proxied)
	if err != nil {
		t.Fatal(err)
	}
	pool := NewPool(raw)
	t.Cleanup(pool.Close)
	return &commitRig{pool: pool, observer: observer, fault: fault}
}

func (r *commitRig) write(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, "insert into commit_probe values (1)"); err != nil {
		return err
	}
	OnCommit(ctx, func() { r.hooks.Add(1) })
	return nil
}
func (r *commitRig) rows(t *testing.T) int {
	t.Helper()
	var n int
	if err := r.observer.QueryRow(context.Background(), "select count(*) from commit_probe").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
func (r *commitRig) waitVisible(t *testing.T) {
	t.Helper()
	testwait.Eventually(t, "the body's row to be visible to the observer", func() bool { return r.rows(t) == 1 })
}
func (r *commitRig) wantHooks(t *testing.T, want int32) {
	t.Helper()
	if got := r.hooks.Load(); got != want {
		t.Fatalf("hooks = %d, want %d", got, want)
	}
}

type transacted struct {
	err error
	at  time.Time
}

func (r *commitRig) transact(ctx context.Context, write func(context.Context, pgx.Tx) error) <-chan transacted {
	done := make(chan transacted, 1)
	go func() { err := Transact(ctx, r.pool, write); done <- transacted{err: err, at: time.Now()} }()
	return done
}
func returned(t *testing.T, done <-chan transacted) transacted {
	t.Helper()
	select {
	case got := <-done:
		return got
	case <-time.After(testwait.Bounded(t, time.Minute, time.Second)):
		t.Fatal("Transact did not return")
		return transacted{}
	}
}
func captureLog(t *testing.T, p *testPool) *testlog.Buffer {
	t.Helper()
	var b testlog.Buffer
	p.log = slog.New(slog.NewTextHandler(&b, nil))
	return &b
}
func logged(log *testlog.Buffer, message string, fields ...string) int {
	n := 0
	for line := range strings.SplitSeq(log.String(), "\n") {
		if !strings.Contains(line, message) {
			continue
		}
		all := true
		for _, field := range fields {
			all = all && strings.Contains(line, field)
		}
		if all {
			n++
		}
	}
	return n
}
func TestACommitWhoseReplyNeverComesIsReadFromTheStore(t *testing.T) {
	t.Parallel()
	rig := newCommitRig(t)
	ctx, cancel := context.WithCancel(poolguard.WithTransactionTracking(context.Background()))
	defer cancel()

	fired := rig.fault.HoldReply(commitMatch, time.Hour)
	done := rig.transact(ctx, rig.write)
	testdb.Met(t, fired)
	rig.waitVisible(t)
	cancel()
	cancelled := time.Now()

	got := returned(t, done)
	if got.err != nil {
		t.Fatalf("Transact = %v, want nil: the store says the transaction committed", got.err)
	}
	rig.wantHooks(t, 1)
	took, bound := got.at.Sub(cancelled), CommitSettleBound+500*time.Millisecond
	t.Logf("Transact returned %s after the cancel", took)
	if took > bound {
		t.Fatalf("Transact returned %s after the cancel, want at most %s", took, bound)
	}
}
func TestACommitCutBeforeItLandedRunsNoHookAndItsRetryDoes(t *testing.T) {
	t.Parallel()
	rig := newCommitRig(t)
	ctx := poolguard.WithTransactionTracking(context.Background())

	fired := rig.fault.Cut(commitMatch, testdb.CutBeforeCommit)
	done := rig.transact(ctx, rig.write)
	testdb.Met(t, fired)

	got := returned(t, done)
	if got.err == nil || errors.Is(got.err, ErrCommitOutcomeUnknown) {
		t.Fatalf("Transact = %v, want the error of a transaction the store says did not commit", got.err)
	}
	rig.wantHooks(t, 0)
	if n := rig.rows(t); n != 0 {
		t.Fatalf("commit_probe holds %d rows after a commit cut before it reached the server, want 0", n)
	}

	if err := Transact(ctx, rig.pool, rig.write); err != nil {
		t.Fatalf("the retry: Transact = %v, want nil", err)
	}
	rig.wantHooks(t, 1)
	if n := rig.rows(t); n != 1 {
		t.Fatalf("commit_probe holds %d rows after the retry, want 1", n)
	}
}

// unsentError is an error pgx would give for a commit that never reached the server.
type unsentError struct{}

func (unsentError) Error() string     { return "nothing reached the server" }
func (unsentError) SafeToRetry() bool { return true }

func TestACommitErrorIsSortedByWhetherTheServerAnswered(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		err  error
		want commitError
	}{
		{"a commit answered ROLLBACK", pgx.ErrTxCommitRollback, commitAnswered},
		{"an ERROR", &pgconn.PgError{Severity: "ERROR", SeverityUnlocalized: "ERROR", Code: "23505"}, commitAnswered},
		{"a wrapped ERROR", fmt.Errorf("commit: %w", &pgconn.PgError{Severity: "ERROR"}), commitAnswered},
		{"an ERROR under a German lc_messages", &pgconn.PgError{Severity: "FEHLER", SeverityUnlocalized: "ERROR"}, commitAnswered},
		{"a FATAL that ends the connection", &pgconn.PgError{Severity: "FATAL", SeverityUnlocalized: "FATAL", Code: "57P01"}, commitAmbiguous},
		{"a PANIC", &pgconn.PgError{Severity: "PANIC", SeverityUnlocalized: "PANIC"}, commitAmbiguous},
		{"an error safe to retry", unsentError{}, commitUnsent},
		{"a connection that ended", io.ErrUnexpectedEOF, commitAmbiguous},
		{"a reply the deadline abandoned", fmt.Errorf("timeout: %w", context.DeadlineExceeded), commitAmbiguous},
	} {
		if got := commitErrorKind(row.err); got != row.want {
			t.Errorf("commitErrorKind(%s: %v) = %d, want %d", row.name, row.err, got, row.want)
		}
	}
}
func TestAnUnreachableStoreLeavesTheOutcomeUnknownUntilItAnswers(t *testing.T) {
	t.Parallel()
	rig := newCommitRig(t)
	log := captureLog(t, rig.pool)
	// parent stays live for the whole test; child, which shares its hold mark, is the only
	// context Transact sees.
	parent := poolguard.WithTransactionTracking(context.Background())
	child, cancel := context.WithCancel(parent)
	defer cancel()

	var xid string
	fired := rig.fault.HoldReply(commitMatch, time.Hour)
	done := rig.transact(child, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "insert into commit_probe values (1)"); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, "select pg_current_xact_id()::text").Scan(&xid); err != nil {
			return err
		}
		OnCommit(ctx, func() { rig.hooks.Add(1) })
		return nil
	})
	testdb.Met(t, fired)
	rig.waitVisible(t)
	cancel()
	rig.fault.Refuse(true)

	got := returned(t, done)
	if !errors.Is(got.err, ErrCommitOutcomeUnknown) {
		t.Fatalf("Transact = %v, want %v", got.err, ErrCommitOutcomeUnknown)
	}
	if !strings.Contains(got.err.Error(), "transaction "+xid) {
		t.Fatalf("Transact = %v, want an error naming transaction %s", got.err, xid)
	}
	// Why the store could not answer: the error of the status read, which readOutcome writes.
	statusRead := "read the status of transaction " + xid + ":"
	if !strings.Contains(got.err.Error(), statusRead) {
		t.Fatalf("Transact = %v, want an error that carries the status read's error (%q)", got.err, statusRead)
	}
	rig.wantHooks(t, 0)
	if n := logged(log, lostReplyUnknown, "transaction="+xid+" ", `status_error="`+statusRead); n != 1 {
		t.Fatalf("when Transact returned, the log held %d lines %q naming transaction %s with the status read's error, want 1; the log:\n%s", n, lostReplyUnknown, xid, log.String())
	}

	// The control transaction: the caller's next transaction, open on the caller's mark before the
	// store answers any read of the watcher's, and for the whole wait. The proxy refuses every
	// connection until it is open, so it opens on the direct pool: the mark it sets is the
	// caller's context's, whichever pool it holds a connection of, and that mark is what the
	// watcher's reads must not wait on.
	held, err := NewPool(rig.observer).BeginTx(parent, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the control transaction on the live parent: %v", err)
	}
	defer func() { _ = held.Rollback(parent) }()
	if _, err := held.Exec(parent, "select 1"); err != nil {
		t.Fatalf("the control transaction: %v", err)
	}
	if !poolguard.HoldsPooledConnection(parent) {
		t.Fatal("the control transaction does not hold the caller's mark")
	}
	rig.fault.Refuse(false)

	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the watcher runs the hooks while the caller's mark holds a connection", func() bool {
		return rig.hooks.Load() == 1
	})

	if !poolguard.HoldsPooledConnection(parent) {
		t.Fatal("the control transaction stopped holding the caller's mark during the wait")
	}
	if _, err := held.Exec(parent, "select 1"); err != nil {
		t.Fatalf("the control transaction after the wait: %v", err)
	}
	if err := held.Commit(parent); err != nil {
		t.Fatalf("commit the control transaction: %v", err)
	}

	time.Sleep(2 * outcomeRetryFirst)
	rig.wantHooks(t, 1)
	if n := logged(log, lostReplyUnknown); n != 1 {
		t.Fatalf("the log holds %d lines %q, want 1", n, lostReplyUnknown)
	}
	if n := logged(log, unknownCommitted, "transaction="+xid+" "); n != 1 {
		t.Fatalf("the log holds %d lines %q naming transaction %s, want 1", n, unknownCommitted, xid)
	}
}
func TestAnOutcomeStillInProgressIsUnknownUntilItEnds(t *testing.T) {
	t.Parallel()
	rig := newCommitRig(t)
	ctx := context.Background()

	open, err := rig.observer.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the direct transaction: %v", err)
	}
	defer func() { _ = open.Rollback(ctx) }()
	if _, err := open.Exec(ctx, "insert into commit_probe values (1)"); err != nil {
		t.Fatalf("insert: %v", err)
	}
	var xid string
	if err := open.QueryRow(ctx, "select pg_current_xact_id()::text").Scan(&xid); err != nil {
		t.Fatalf("read the direct transaction's id: %v", err)
	}

	reading, stop := context.WithTimeout(ForConcurrentWorker(ctx), 200*time.Millisecond)
	got, err := readOutcome(reading, rig.pool, xid)
	stop()
	if got != outcomeUnknown || err == nil {
		t.Fatalf("readOutcome of a transaction in progress = %d, %v; want outcomeUnknown and an error", got, err)
	}

	if err := open.Commit(ctx); err != nil {
		t.Fatalf("commit the direct transaction: %v", err)
	}
	reading, stop = context.WithTimeout(ForConcurrentWorker(ctx), outcomeReadBound)
	defer stop()
	if got, err := readOutcome(reading, rig.pool, xid); got != outcomeCommitted || err != nil {
		t.Fatalf("readOutcome of a committed transaction = %d, %v; want outcomeCommitted", got, err)
	}
}

// A transaction still in progress when its reply is lost, which then aborts: the outcome is
// unknown at first, and the watcher reads the abort and drops the hooks. Every status is
// PostgreSQL's own; only the lost reply's error is given.
func TestTheWatcherDropsTheHooksOfATransactionThatAborts(t *testing.T) {
	t.Parallel()
	rig := newCommitRig(t)
	log := captureLog(t, rig.pool)
	ctx := context.Background()
	open, err := rig.observer.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the direct transaction: %v", err)
	}
	defer func() { _ = open.Rollback(ctx) }()
	if _, err := open.Exec(ctx, "insert into commit_probe values (1)"); err != nil {
		t.Fatalf("insert: %v", err)
	}
	var xid string
	if err := open.QueryRow(ctx, "select pg_current_xact_id()::text").Scan(&xid); err != nil {
		t.Fatalf("read the direct transaction's id: %v", err)
	}
	err = settleLostReply(ctx, rig.pool, xid, []func(){func() { rig.hooks.Add(1) }}, io.ErrUnexpectedEOF)
	if !errors.Is(err, ErrCommitOutcomeUnknown) {
		t.Fatalf("the reply lost while the transaction is in progress = %v, want %v", err, ErrCommitOutcomeUnknown)
	}
	rig.wantHooks(t, 0)
	if n := logged(log, lostReplyUnknown, "transaction="+xid+" "); n != 1 {
		t.Fatalf("the log holds %d lines %q naming transaction %s, want 1", n, lostReplyUnknown, xid)
	}
	if err := open.Rollback(ctx); err != nil {
		t.Fatalf("roll the direct transaction back: %v", err)
	}
	testwait.WithinPolling(t, 5*time.Second, testwait.Poll, "the watcher to read the abort and drop the hooks", func() bool {
		return logged(log, unknownAborted, "transaction="+xid+" ") == 1
	})
	rig.wantHooks(t, 0)
	if n := rig.rows(t); n != 0 {
		t.Fatalf("the rolled-back transaction left %d rows, want 0", n)
	}
}
func TestAnOutcomeReadWhoseCommitReplyIsWithheldEndsAtItsBound(t *testing.T) {
	t.Parallel()
	t.Run("the read", func(t *testing.T) {
		rig := newCommitRig(t)
		ctx := context.Background()
		tx, err := rig.observer.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		xid, err := insertProbe(ctx, tx, 1)
		if err != nil {
			t.Fatalf("insert: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit: %v", err)
		}
		fired := rig.fault.HoldReply("pg_xact_status", time.Hour)
		reading, cancel := context.WithTimeout(ForConcurrentWorker(poolguard.WithTransactionTracking(context.Background())), outcomeReadBound)
		defer cancel()
		start := time.Now()
		got, err := readOutcome(reading, rig.pool, xid)
		elapsed := time.Since(start)
		testdb.Met(t, fired)
		if got != outcomeCommitted || err != nil {
			t.Fatalf("readOutcome = %v, %v; want committed: the status was read before the COMMIT", got, err)
		}
		t.Logf("the read returned after %s", elapsed)
		// A COMMIT given the grace a caller's commit has ends at outcomeReadBound plus
		// commitReplyBound; half that grace over the read's own bound leaves a loaded runner room
		// and still tells the two apart.
		if bound := outcomeReadBound + commitReplyBound/2; elapsed > bound {
			t.Fatalf("readOutcome returned after %s, want at most %s: its COMMIT has no grace", elapsed, bound)
		}
	})
	t.Run("the settlement", func(t *testing.T) {
		rig := newCommitRig(t)
		log := captureLog(t, rig.pool)
		parent := poolguard.WithTransactionTracking(context.Background())
		child, cancel := context.WithCancel(parent)
		defer cancel()
		fired := rig.fault.HoldReply(commitMatch, time.Hour)
		done := rig.transact(child, rig.write)
		testdb.Met(t, fired)
		rig.waitVisible(t)
		held := rig.fault.HoldReply("pg_xact_status", time.Hour)
		cancelled := time.Now()
		cancel()
		got := returned(t, done)
		testdb.Met(t, held)
		if got.err != nil {
			t.Fatalf("Transact = %v, want nil: the store said the transaction committed", got.err)
		}
		rig.wantHooks(t, 1)
		if n := logged(log, lostReplyCommitted); n != 1 {
			t.Fatalf("the log holds %d lines %q, want 1", n, lostReplyCommitted)
		}
		elapsed := got.at.Sub(cancelled)
		t.Logf("Transact returned %s after the cancel", elapsed)
		if elapsed > CommitSettleBound+500*time.Millisecond {
			t.Fatalf("Transact returned %s after the cancel, want at most %s", elapsed, CommitSettleBound+500*time.Millisecond)
		}
	})
}
