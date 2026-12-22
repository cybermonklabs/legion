package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// raisesRecoveryCall is the name the boot tells bootCallBegan its recovery of the raises an
// earlier daemon left by (outbox.recoverRaises, the settle's first step).
const raisesRecoveryCall = "recover raises"

// raisesRecoveryRead is the recovery's read of the raises an earlier daemon left, as a LIKE
// pattern on its text.
const raisesRecoveryRead = "%from message_raises where project = $1 and id <= $2 order by id%"

// raisesLock is the statement the test holds message_raises with: the whole table, so the
// recovery's read waits on it whatever rows it reads.
const raisesLock = "lock table message_raises in access exclusive mode"

// raisesRecoveryBoot is a migrated workflow daemon's configuration, the test's own store over its
// database, and a fake runtime whose boot orphan reconciliation, the last step before the settle,
// has the test take its lock (reconcileTakesLock), so the recovery that runs next waits on it.
func raisesRecoveryBoot(t *testing.T) (config.Config, *store.Store, *reconcileTakesLock, overrides) {
	t.Helper()
	cfg := workflowConfig(t, workflowNATS(t))
	st := openTestStore(t, cfg)
	if _, err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	rt := &reconcileTakesLock{Runtime: fake.NewRuntime(), lock: newLockOnCall(t)}
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	return cfg, st, rt, o
}

// The recovery of the raises an earlier daemon left has a bound of its own, as the restore of the
// held catch-ups after it has, and a read of message_raises that does not answer fails the boot at
// that bound. The recovery runs under pg.BoundAfterAcquire: each of its transactions waits at most
// replayAcquire for a connection and runs at most its bound from the moment it holds one. The test
// sets that bound to 5 s (bootCall) and holds message_raises locked from the boot's orphan
// reconciliation on, so the recovery's read of the raises waits on that lock in Postgres; it keeps
// the lock until the boot has failed. The read must end at its bound (within half a second before
// and a second and a half after), the boot must fail no later than two and a half seconds after
// that with the read's deadline, and bootCallBegan must have been told of the recovery with the
// deadline pg.BoundAfterAcquire gives it (heldCatchUpsRestoreBound's formula).
//
// The control: a recovery on the settle's own context, which has no deadline; the read still waits
// 2 s past its bound, and the test fails there.
func TestBootBudgetARaisesRecoveryThatDoesNotAnswerFailsTheBootAtItsBound(t *testing.T) {
	// Not parallel: it holds the read to end within half a second before and a second and a half
	// after its bound, windows of real time that the load of the package's parallel tests could
	// push it past.
	const bound = 5 * time.Second
	cfg, st, rt, o := raisesRecoveryBoot(t)
	b := bootRow(t, cfg, o, raisesRecoveryCall, bound)

	lock := rt.lock.hold(t, st.Pool().Config(), b.done, b.logs, "the table message_raises", raisesLock)
	read := awaitWaiter(t, st.Pool(), b.done, b.logs, "the boot's read of the raises an earlier daemon left", raisesRecoveryRead, lock)
	t.Logf("the boot's read of the raises waits on the lock on %s from %s: %s", lock.what, read.began.UTC().Format(time.RFC3339Nano), read.query)
	deadline := read.began.Add(bound)
	ended, cut := read.awaitWaitEnd(t, st.Pool(), deadline.Add(2*time.Second))
	if !cut {
		_, told := b.calls.report(b.call)
		t.Fatalf("the boot's read of the raises still waited on the lock on %s %s after it began at %s, past the bound of %s and 2 s more; bootCallBegan was told of %q: %t (it was told of %q); log:\n%s",
			lock.what, ended.Sub(read.began), read.began.UTC().Format(time.RFC3339Nano), bound, b.call, told, b.calls.told(), b.logs)
	}
	failed := awaitLogged(t, b.logs, "legion daemon stopping", "legion daemon started", ended.Add(bootEndGuard))
	lock.rollback(t)
	b.calls.requireBound(t, raisesRecoveryCall, heldCatchUpsRestoreBound(bound))
	b.requireFailedAt(t, ended, deadline, failed, "carry the raises an earlier daemon left: ", "read the raises an earlier daemon left: ")
}

// A stop of the daemon while the recovery of the raises waits ends the boot at once: the
// recovery's bound is a child of the daemon's context, which the stop cancels. The recovery keeps
// its production bound, bootTimeout once it holds a connection, so its deadline is more than 20 s
// off when the test stops the daemon, while its read waits on message_raises, which the test holds
// locked; run must return nil within 5 s, having stopped its boot short, never started, and needed
// none of its stop's budget, the read must no longer wait on the lock, and bootCallBegan must have
// been told of the recovery with the deadline pg.BoundAfterAcquire gives it with bootTimeout.
//
// The control: a recovery bootCallBegan is not told of fails the report; one on a context the stop
// does not end fails the stop's 5 s guard.
func TestBootBudgetAStopWhileTheRaisesRecoveryWaitsEndsTheBootAtOnce(t *testing.T) {
	// Not parallel: it holds run to return within 5 s of the stop, a window of real time that the
	// load of the package's parallel tests could push it past.
	cfg, st, rt, o := raisesRecoveryBoot(t)
	calls := recordBootCalls(&o)
	cancel, done, logs := runLogging(t, cfg, o)

	lock := rt.lock.hold(t, st.Pool().Config(), done, logs, "the table message_raises", raisesLock)
	read := awaitWaiter(t, st.Pool(), done, logs, "the boot's read of the raises an earlier daemon left", raisesRecoveryRead, lock)
	stopDuringBootCall(t, calls, raisesRecoveryCall, heldCatchUpsRestoreBound(bootTimeout), cancel, done, logs)
	if waits, err := read.stillWaits(testwait.Context(t), st.Pool()); err != nil {
		t.Fatalf("read whether the boot's read of the raises still waits on the lock on message_raises: %v", err)
	} else if waits {
		t.Errorf("the boot's read of the raises still waits on the lock on message_raises after the daemon stopped: the stop did not end it")
	}
}
