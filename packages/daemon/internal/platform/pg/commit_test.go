package pg

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/poolguard"
	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg/commitfixture"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	commitMatch        = "insert into commit_probe"
	lostReplyCommitted = "store: a commit's reply was lost; the store says the transaction committed"
	lostReplyUnknown   = "store: a commit's reply was lost and the store cannot say whether it landed; its commit hooks wait until it can"
	unknownCommitted   = "store: a transaction whose outcome was unknown committed; its commit hooks run now"
	unknownAborted     = "store: a transaction whose outcome was unknown did not commit; its commit hooks are dropped"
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
	raw, observer, fault := commitfixture.Open(t)
	pool := NewPool(raw)
	commitfixture.CloseAtEnd(t, pool.Close)
	return &commitRig{pool: pool, observer: observer, fault: fault}
}

func (r *commitRig) write(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, "insert into commit_probe values (1)"); err != nil {
		return err
	}
	OnCommit(ctx, func() { r.hooks.Add(1) })
	return nil
}
func (r *commitRig) rows(t *testing.T, ctx context.Context) int {
	t.Helper()
	var n int
	if err := r.observer.QueryRow(ctx, "select count(*) from commit_probe").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
func (r *commitRig) waitVisible(t *testing.T) {
	t.Helper()
	ctx := testwait.Context(t)
	testwait.Eventually(t, "the body's row to be visible to the observer", func() bool { return r.rows(t, ctx) == 1 })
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
	return transactAsync(ctx, r.pool, write)
}

func transactAsync(ctx context.Context, pool BeginPool, write func(context.Context, pgx.Tx) error) <-chan transacted {
	done := make(chan transacted, 1)
	go func() { err := Transact(ctx, pool, write); done <- transacted{err: err, at: time.Now()} }()
	return done
}
func returned(t *testing.T, done <-chan transacted) transacted {
	t.Helper()
	ctx := testwait.Context(t)
	select {
	case got := <-done:
		return got
	case <-ctx.Done():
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

func unknownAfterStatusTimeout(err error) *outcomeUnknownError {
	var unknown *outcomeUnknownError
	if errors.As(err, &unknown) && errors.Is(unknown.status, context.DeadlineExceeded) {
		return unknown
	}
	return nil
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
	switch {
	case unknownAfterStatusTimeout(got.err) != nil:
		testwait.Eventually(t, "the committed transaction's hook to run", func() bool { return rig.hooks.Load() == 1 })
	case got.err != nil:
		t.Fatalf("Transact = %v, want a confirmed commit or a status read timeout", got.err)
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
	log := captureLog(t, rig.pool)
	ctx := poolguard.WithTransactionTracking(context.Background())

	fired := rig.fault.Cut(commitMatch, testdb.CutBeforeCommit)
	done := rig.transact(ctx, rig.write)
	testdb.Met(t, fired)

	got := returned(t, done)
	unknown := unknownAfterStatusTimeout(got.err)
	var aborted *notCommittedError
	switch {
	case unknown != nil:
		// If the first status read timed out, the watcher can still confirm the abort.
		transaction := "transaction=" + unknown.xid + " "
		status := testwait.Until(t, "the watcher to record the outcome of transaction "+unknown.xid, func() (string, bool) {
			switch {
			case logged(log, unknownCommitted, transaction) != 0:
				return "committed", true
			case logged(log, unknownAborted, transaction) == 1:
				return "aborted", true
			default:
				return "", false
			}
		})
		if status != "aborted" {
			t.Fatalf("the watcher recorded transaction %s as %s, want aborted", unknown.xid, status)
		}
	case !errors.As(got.err, &aborted):
		t.Fatalf("Transact = %v, want a confirmed abort or a status read timeout", got.err)
	}
	rig.wantHooks(t, 0)
	if n := rig.rows(t, testwait.Context(t)); n != 0 {
		t.Fatalf("commit_probe holds %d rows after a commit cut before it reached the server, want 0", n)
	}

	if err := Transact(ctx, rig.pool, rig.write); err != nil {
		t.Fatalf("the retry: Transact = %v, want nil", err)
	}
	rig.wantHooks(t, 1)
	if n := rig.rows(t, testwait.Context(t)); n != 1 {
		t.Fatalf("commit_probe holds %d rows after the retry, want 1", n)
	}
}

func TestAnUnreachableStoreLeavesTheOutcomeUnknownUntilItAnswers(t *testing.T) {
	t.Parallel()
	rig := newCommitRig(t)
	log := captureLog(t, rig.pool)
	waits := clocktest.New(time.Now())
	rig.pool.clock = waits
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
	waits.AwaitArmed(t, "the watcher's first wait", 1)
	waits.Advance(outcomeRetryFirst)
	waits.AwaitArmed(t, "the watcher's wait after the store refused its read", 1)
	rig.wantHooks(t, 0)
	rig.fault.Refuse(false)
	waits.Advance(2 * outcomeRetryFirst)

	testwait.Eventually(t, "the watcher runs the hooks while the caller's mark holds a connection", func() bool {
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

	if armed := waits.Armed(); len(armed) != 0 {
		t.Fatalf("the watcher waits for another read at %v after the store said the transaction committed, want none", armed)
	}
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
	retries := ForConcurrentWorker(testwait.Context(t))
	testwait.Eventually(t, "the committed transaction's outcome", func() bool {
		reading, stop := context.WithTimeout(retries, outcomeReadBound)
		defer stop()
		got, err := readOutcome(reading, rig.pool, xid)
		if got == outcomeUnknown && errors.Is(err, context.DeadlineExceeded) {
			return false
		}
		if got == outcomeAborted {
			t.Fatal("readOutcome reported aborted for the committed transaction")
		}
		if got != outcomeCommitted || err != nil {
			t.Fatalf("readOutcome of a committed transaction = %d, %v; want outcomeCommitted", got, err)
		}
		return true
	})
}

// A transaction still in progress when its reply is lost, which then aborts: the outcome is
// unknown at first, so the uncertainty hooks run before settleLostReply returns, and the watcher
// reads the abort and drops the hooks. Every status is PostgreSQL's own; only the lost reply's
// error is given.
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
	var unsure atomic.Int32
	err = settleLostReply(ctx, rig.pool, xid, []func(){func() { rig.hooks.Add(1) }}, []func(){func() { unsure.Add(1) }}, io.ErrUnexpectedEOF)
	if !errors.Is(err, ErrCommitOutcomeUnknown) {
		t.Fatalf("the reply lost while the transaction is in progress = %v, want %v", err, ErrCommitOutcomeUnknown)
	}
	rig.wantHooks(t, 0)
	if n := unsure.Load(); n != 1 {
		t.Fatalf("the uncertainty hook ran %d times when settleLostReply returned, want once", n)
	}
	if n := logged(log, lostReplyUnknown, "transaction="+xid+" "); n != 1 {
		t.Fatalf("the log holds %d lines %q naming transaction %s, want 1", n, lostReplyUnknown, xid)
	}
	if err := open.Rollback(ctx); err != nil {
		t.Fatalf("roll the direct transaction back: %v", err)
	}
	testwait.Eventually(t, "the watcher to read the abort and drop the hooks", func() bool {
		return logged(log, unknownAborted, "transaction="+xid+" ") == 1
	})
	rig.wantHooks(t, 0)
	if n := unsure.Load(); n != 1 {
		t.Fatalf("the uncertainty hook ran %d times once the watcher read the abort, want still once", n)
	}
	if n := rig.rows(t, testwait.Context(t)); n != 0 {
		t.Fatalf("the rolled-back transaction left %d rows, want 0", n)
	}
}

// joinedHooks records the order the hooks of a transaction ran in.
type joinedHooks struct {
	mu  sync.Mutex
	ran []string
}

func (h *joinedHooks) hook(name string) func() {
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.ran = append(h.ran, name)
	}
}

func (h *joinedHooks) order() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.ran)
}

// A commit whose outcome the store cannot say runs the hooks its write registered for that case
// (OnCommitOutcomeUnknown) once, on the owner's goroutine, before TransactRaw returns and before
// its commit hooks, which wait for the store's answer: a caller that fences what such a commit may
// have done has its fence in place when TransactRaw returns, and the commit hooks find it there
// when they run.
func TestAnUnknownOutcomeRunsItsUncertaintyHooksBeforeTransactReturns(t *testing.T) {
	t.Parallel()
	rig := newCommitRig(t)
	ctx := poolguard.WithTransactionTracking(context.Background())
	var hooks joinedHooks

	fired := rig.fault.Cut(commitMatch, testdb.CutAfterCommitRefusing)
	err := Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := insertProbe(ctx, tx, 1); err != nil {
			return err
		}
		OnCommit(ctx, hooks.hook("committed"))
		OnCommitOutcomeUnknown(ctx, hooks.hook("unknown"))
		return nil
	})
	testdb.Met(t, fired)
	if !errors.Is(err, ErrCommitOutcomeUnknown) {
		t.Fatalf("Transact = %v, want %v", err, ErrCommitOutcomeUnknown)
	}
	if got := hooks.order(); !slices.Equal(got, []string{"unknown"}) {
		t.Fatalf("when Transact returned, the hooks ran %v, want [unknown]: the commit hooks wait for the store", got)
	}

	rig.fault.Refuse(false)
	testwait.Eventually(t, "the commit hook to run once the store says the transaction committed", func() bool {
		return len(hooks.order()) == 2
	})
	if got := hooks.order(); !slices.Equal(got, []string{"unknown", "committed"}) {
		t.Fatalf("once the store answered, the hooks ran %v, want [unknown committed]", got)
	}
}

// A commit whose outcome the store can say runs none of its uncertainty hooks
// (OnCommitOutcomeUnknown), whatever that outcome: a commit the server answered, a lost reply the
// store says committed or did not, a commit the server refused with an ERROR, and a write that
// failed before its commit.
func TestACommitWhoseOutcomeIsKnownRunsNoUncertaintyHook(t *testing.T) {
	t.Parallel()
	rig := newCommitRig(t)
	insert := func(ctx context.Context, tx pgx.Tx, id int) error {
		_, err := insertProbe(ctx, tx, id)
		return err
	}
	failed := errors.New("the write fails")
	probeID := 0
	for _, row := range []struct {
		name  string
		cut   testdb.Cut
		write func(ctx context.Context, tx pgx.Tx, id int) error
		fails bool
	}{
		{name: "a commit the server answered", write: insert},
		{name: "a lost reply the store says committed", cut: testdb.CutAfterCommit, write: insert},
		{name: "a lost reply the store says did not commit", cut: testdb.CutBeforeCommit, write: insert, fails: true},
		{name: "a commit the server refused", write: func(ctx context.Context, tx pgx.Tx, _ int) error {
			_, err := tx.Exec(ctx, "create temp table d (id int unique deferrable initially deferred) on commit drop; insert into d values (1),(1)")
			return err
		}, fails: true},
		{name: "a write that failed", write: func(context.Context, pgx.Tx, int) error { return failed }, fails: true},
	} {
		var err error
		var unsure int32
		// Judge the hook on the attempt whose first status read answers. A cut
		// transaction whose outcome is unknown can have committed its probe.
		testwait.Eventually(t, row.name+" to return a known outcome", func() bool {
			ctx, stop := context.WithTimeout(poolguard.WithTransactionTracking(t.Context()), testwait.Bounded(t, time.Minute, testwait.Margin))
			defer stop()
			probeID++
			var attemptUnsure atomic.Int32
			var fired <-chan struct{}
			if row.cut != 0 {
				fired = rig.fault.Cut(commitMatch, row.cut)
			}
			err = Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				OnCommitOutcomeUnknown(ctx, func() { attemptUnsure.Add(1) })
				return row.write(ctx, tx, probeID)
			})
			if fired != nil {
				testdb.Met(t, fired)
			}
			unsure = attemptUnsure.Load()
			return row.cut == 0 || unknownAfterStatusTimeout(err) == nil
		})
		switch {
		case errors.Is(err, ErrCommitOutcomeUnknown):
			t.Errorf("%s: Transact = %v, want an outcome the store says", row.name, err)
		case row.fails && err == nil:
			t.Errorf("%s: Transact = nil, want the error of a transaction that did not commit", row.name)
		case !row.fails && err != nil:
			t.Errorf("%s: Transact = %v, want nil", row.name, err)
		}
		if unsure != 0 {
			t.Errorf("%s: the uncertainty hook ran %d times, want none", row.name, unsure)
		}
	}
}

// settlementPool puts only the first status read through the fault proxy. If that
// read times out, the watcher cannot trigger the held-reply signal on its own read.
type settlementPool struct {
	*testPool
	observer *pgxpool.Pool
	read     atomic.Bool
}

func (p *settlementPool) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	if options.AccessMode == pgx.ReadOnly && p.read.Swap(true) {
		return p.observer.BeginTx(ctx, options)
	}
	return p.testPool.BeginTx(ctx, options)
}

func statusQueryTimedOut(err error, held <-chan struct{}) bool {
	if !errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	select {
	case <-held:
		return false
	default:
		return true
	}
}

// measureHeldOutcomeRead retries only a setup timeout before the fault is met.
// Each attempt owns its fixture, so a late hook or proxy fault cannot carry over.
func measureHeldOutcomeRead(t *testing.T, attempt func(*testing.T) bool) {
	t.Helper()
	testwait.Eventually(t, "a status read to reach the COMMIT whose reply is withheld", func() bool {
		measured := false
		ok := t.Run("attempt", func(t *testing.T) {
			measured = attempt(t)
			if !measured {
				t.Skip("status read timed out before the COMMIT reply was held; retrying")
			}
		})
		return measured || !ok
	})
}

func TestAnOutcomeReadWhoseCommitReplyIsWithheldEndsAtItsBound(t *testing.T) {
	t.Parallel()
	t.Run("the read", func(t *testing.T) {
		measureHeldOutcomeRead(t, func(t *testing.T) bool {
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
			if got == outcomeUnknown && statusQueryTimedOut(err, fired) {
				return false
			}
			testdb.Met(t, fired)
			t.Logf("the read returned after %s", elapsed)
			// A COMMIT given the grace a caller's commit has ends at outcomeReadBound plus
			// commitReplyBound; half that grace over the read's own bound leaves a loaded runner room
			// and still tells the two apart.
			if bound := outcomeReadBound + commitReplyBound/2; elapsed > bound {
				t.Fatalf("readOutcome returned after %s, want at most %s: its COMMIT has no grace", elapsed, bound)
			}
			if got != outcomeCommitted || err != nil {
				t.Fatalf("readOutcome = %v, %v; want committed: the status was read before the COMMIT", got, err)
			}
			return true
		})
	})
	t.Run("the settlement", func(t *testing.T) {
		measureHeldOutcomeRead(t, func(t *testing.T) bool {
			rig := newCommitRig(t)
			pool := &settlementPool{testPool: rig.pool, observer: rig.observer}
			log := captureLog(t, rig.pool)
			parent := poolguard.WithTransactionTracking(context.Background())
			child, cancel := context.WithCancel(parent)
			defer cancel()
			fired := rig.fault.HoldReply(commitMatch, time.Hour)
			done := transactAsync(child, pool, rig.write)
			testdb.Met(t, fired)
			rig.waitVisible(t)
			held := rig.fault.HoldReply("pg_xact_status", time.Hour)
			cancelled := time.Now()
			cancel()
			got := returned(t, done)
			var unknown *outcomeUnknownError
			if errors.As(got.err, &unknown) && statusQueryTimedOut(unknown.status, held) {
				return false
			}
			testdb.Met(t, held)
			elapsed := got.at.Sub(cancelled)
			t.Logf("Transact returned %s after the cancel", elapsed)
			if elapsed > CommitSettleBound+500*time.Millisecond {
				t.Fatalf("Transact returned %s after the cancel, want at most %s", elapsed, CommitSettleBound+500*time.Millisecond)
			}
			if got.err != nil {
				t.Fatalf("Transact = %v, want nil: the store said the transaction committed", got.err)
			}
			rig.wantHooks(t, 1)
			if n := logged(log, lostReplyCommitted); n != 1 {
				t.Fatalf("the log holds %d lines %q, want 1", n, lostReplyCommitted)
			}
			return true
		})
	})
}
