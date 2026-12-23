package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const boundSlack = 10 * time.Millisecond

const heldCatchUpsRead = "%where kind = 'notice' and next_at > $1 and project = $2 order by id%"

func heldCatchUpBoot(t *testing.T) (config.Config, *store.Store) {
	t.Helper()
	cfg := workflowConfig(t, workflowNATS(t))
	st := openTestStore(t, cfg)
	ctx := context.Background()
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	issue := cfg.Project + "-1"
	row := mustOutboxRow(t, issue, record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "the tree of " + issue,
		PacedAt: record.CatchUpHeldAt, PacedFrom: time.Now().UTC(), CatchUp: &record.CatchUp{Generation: 1, Launch: 1}}, record.CatchUpHeldAt)
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.NewStore().EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		t.Fatalf("hold a catch-up in the outbox: %v", err)
	}
	return cfg, st
}

func heldCatchUpOverrides(rt runtime.Runtime) overrides {
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.holdOutbox = func(row record.OutboxRow) bool { return row.Kind == record.OutboxKindNotice }
	return o
}

type reconcileTakesLock struct {
	*fake.Runtime
	lock *lockOnCall
}

func (r *reconcileTakesLock) ReconcileOrphans(ctx context.Context, known []runtime.Known, grace time.Duration) error {
	if grace == 0 {
		r.lock.take()
	}
	return r.Runtime.ReconcileOrphans(ctx, known, grace)
}

type bootCallReport struct {
	began, deadline time.Time
}

func (r bootCallReport) bound() time.Duration { return r.deadline.Sub(r.began) }

type bootCallRecorder struct {
	mu    sync.Mutex
	calls map[string]bootCallReport
	names []string
}

func recordBootCalls(o *overrides) *bootCallRecorder {
	r := &bootCallRecorder{calls: map[string]bootCallReport{}}
	then := o.bootCallBegan
	o.bootCallBegan = func(call string, began, deadline time.Time) {
		r.began(call, began, deadline)
		if then != nil {
			then(call, began, deadline)
		}
	}
	return r
}

func (r *bootCallRecorder) began(call string, began, deadline time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.names = append(r.names, call)
	if _, told := r.calls[call]; !told {
		r.calls[call] = bootCallReport{began: began, deadline: deadline}
	}
}

func (r *bootCallRecorder) report(call string) (bootCallReport, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	report, told := r.calls[call]
	return report, told
}

func (r *bootCallRecorder) told() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.names)
}

func (r *bootCallRecorder) requireBound(t *testing.T, call string, bound time.Duration) (bootCallReport, bool) {
	t.Helper()
	report, told := r.report(call)
	if !told {
		t.Errorf("bootCallBegan was told of no call %q, so the call had no bound of its own of %s; it was told of %q", call, bound, r.told())
		return report, false
	}
	if given := report.bound(); given < bound-boundSlack || given > bound+boundSlack {
		t.Errorf("the call %q was given %s (made at %s, its deadline %s), want its own bound of %s",
			call, given, report.began.UTC().Format(time.RFC3339Nano), report.deadline.UTC().Format(time.RFC3339Nano), bound)
	}
	return report, true
}

type runtimeCallEnded struct {
	claim                     claim.Token
	began, returned, deadline time.Time
	err                       error
}

type heldSuspend struct {
	*fake.Runtime
	clock   *clocktest.Fake
	hold    time.Duration
	waiting chan struct{}
	ended   chan runtimeCallEnded
}

func (r *heldSuspend) Suspend(ctx context.Context, loc runtime.Locator) error {
	began := r.clock.Now()
	timer := r.clock.NewTimer(r.hold)
	defer timer.Stop()
	r.waiting <- struct{}{}
	var err error
	select {
	case <-timer.C():
		err = ctx.Err()
		if err == nil {
			err = r.Runtime.Suspend(ctx, loc)
		}
	case <-ctx.Done():
		err = ctx.Err()
	}
	select {
	case r.ended <- runtimeCallEnded{claim: loc.Claim, began: began, returned: r.clock.Now(), err: err}:
	default:
	}
	return err
}

func lineTime(t *testing.T, line string) time.Time {
	t.Helper()
	var entry struct {
		Time time.Time `json:"time"`
	}
	if err := json.Unmarshal([]byte(line), &entry); err != nil || entry.Time.IsZero() {
		t.Fatalf("read the time of the line %s: %v", line, err)
	}
	return entry.Time
}

func (w lockWaiter) awaitWaitEnd(t *testing.T, pool *store.Pool, until time.Time) (time.Time, bool) {
	t.Helper()
	ctx := testwait.Context(t)
	tick := time.NewTicker(lockPoll)
	defer tick.Stop()
	for {
		waits, err := w.stillWaits(ctx, pool)
		at := time.Now()
		if err != nil {
			t.Fatalf("read whether the statement %q still waits on the lock on %s: %v", w.query, w.lock.what, err)
		}
		if !waits {
			return at, true
		}
		if at.After(until) {
			return at, false
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatalf("the statement %q still waited on the lock on %s when testwait.Context ended", w.query, w.lock.what)
		}
	}
}

func (l *testLock) rollback(t *testing.T) {
	t.Helper()
	if err := l.tx.Rollback(testwait.Context(t)); err != nil {
		t.Fatalf("let the lock on %s go: %v", l.what, err)
	}
}

func receiveBeforeReturn[T any](t *testing.T, what string, ch <-chan T, done <-chan error, logs *syncBuffer) T {
	t.Helper()
	var v T
	select {
	case v = <-ch:
	case err := <-done:
		t.Fatalf("run returned %v before %s; log:\n%s", err, what, logs)
	case <-testwait.Context(t).Done():
		t.Fatalf("%s never came; log:\n%s", what, logs)
	}
	return v
}

func seedSessionTakers(t *testing.T, cfg config.Config, issues ...string) []claim.Token {
	t.Helper()
	project := claimProjectOf(t, cfg)
	token := projectTokens(t, project)
	holder := token("LEGION-900", claim.RoleImplementer)
	rows := []conflictRow{{holder, "LEGION-900", "ses_held", "/sessions/900.jsonl", supervise.StateIdle}}
	takers := make([]claim.Token, len(issues))
	for i, issue := range issues {
		takers[i] = token(issue, claim.RoleImplementer)
		rows = append(rows, conflictRow{takers[i], issue, "ses_held", fmt.Sprintf("/sessions/%d.jsonl", 901+i), supervise.StateIdle})
	}
	seedConflicts(t, cfg.PostgresDSN, project, rows, `($1, 'session', 'ses_held', $2)`, project, string(holder))
	return takers
}

func holdUnheldName(t *testing.T, cfg config.Config, st *store.Store) *testLock {
	t.Helper()
	project := claimProjectOf(t, cfg)
	waiter := projectTokens(t, project)("LEGION-913", claim.RoleImplementer)
	seedConflicts(t, cfg.PostgresDSN, project, []conflictRow{
		{waiter, "LEGION-913", "ses_waiter", "/sessions/2026-11-16T00-00-00-000Z_a-waiter.jsonl", supervise.StateIdle},
	}, "")
	return holdLock(t, st.Pool().Config(), "the session name a-waiter", `insert into claim_sessions (project, kind, name, claim) values ($1, 'file-id', 'a-waiter', $2)`,
		project, string(waiter))
}

func stopDuringBootCall(t *testing.T, calls *bootCallRecorder, call string, bound time.Duration, cancel context.CancelFunc, done <-chan error, logs *syncBuffer) {
	t.Helper()
	if report, told := calls.report(call); !told {
		t.Logf("bootCallBegan was told of no call %q by the stop (it was told of %q); the test stops the daemon all the same", call, calls.told())
	} else if left := time.Until(report.deadline); left < 20*time.Second {
		t.Fatalf("the call %q's deadline is %s away at the stop, want at least 20 s, so a call that ignored the stop could not reach it inside the stop's 5 s", call, left)
	}
	_, stopLog := stopRun(t, cancel, done, logs, 5*time.Second)
	if logLine(stopLog, "legion daemon stopped its boot short") == "" {
		t.Errorf("the stop did not say the daemon stopped its boot short:\n%s", stopLog)
	}
	neverStarted(t, stopLog)
	neededNoBudget(t, stopLog)
	calls.requireBound(t, call, bound)
}

const outboxLock = "lock table outbox in access exclusive mode"

func heldCatchUpsRestoreBound(write time.Duration) time.Duration {
	return replayAcquire + write + pg.CommitSettleBound
}

// The restore of the catch-ups the previous daemon left held has a bound of its own, and a read of
// them that does not answer fails the boot at that bound. The restore runs under
// pg.BoundAfterAcquire (plan.heldCatchUpsRestore): its transaction waits at most replayAcquire for a
// connection, and runs at most its bound from the moment it holds one. The test sets that bound to
// 5 s (bootCall) and holds the outbox locked from the boot's orphan reconciliation on
// (reconcileTakesLock), so the restore's read (record.Store.WaitingNotices), the statement after
// its BEGIN, waits on that lock in Postgres. It keeps the lock until the boot has failed and never
// cancels the read itself, and holds the read as each row of
// TestBootBudgetEachClaimStepCallEndsAtItsOwnBound holds its blocked call (bootRow,
// requireFailedAt): the read must end the restore's bound after it began, within half a second
// before and a second and a half after, and the boot must fail no later than two and a half
// seconds after that moment, by the `legion daemon stopping` line's time, with the read's error, a
// deadline. The read's start and end are read from PostgreSQL (pg_stat_activity.query_start,
// pg_blocking_pids), apart from the daemon's stop. bootCallBegan's report of the restore must give
// its context the deadline pg.BoundAfterAcquire gives it with that bound
// (heldCatchUpsRestoreBound).
//
// The control: the restore on main's bound of bootTimeout that ignores bootCall, or on no bound
// bootCallBegan is told of. The read still waits 2 s past bootCall after its start, or the restore
// has no report, and the test fails there.
//
//nolint:paralleltest // it holds the restore's read to end within half a second before and a second and a half after its bound, and the boot's failure to within two and a half seconds of it, windows of real time that the load of the package's parallel tests could push it past.
func TestBootBudgetAHeldCatchUpReadThatDoesNotAnswerFailsTheBootAtTheRestoresBound(t *testing.T) {
	const bound = 5 * time.Second
	cfg, st := heldCatchUpBoot(t)
	rt := &reconcileTakesLock{Runtime: fake.NewRuntime(), lock: newLockOnCall(t)}
	b := bootRow(t, cfg, heldCatchUpOverrides(rt), heldCatchUpsRestoreCall, bound)

	lock := rt.lock.hold(t, st.Pool().Config(), b.done, b.logs, "the table outbox", outboxLock)
	read := awaitWaiter(t, st.Pool(), b.done, b.logs, "the boot's read of the held catch-ups", heldCatchUpsRead, lock)
	t.Logf("the boot's read of the held catch-ups waits on the lock on %s from %s: %s", lock.what, read.began.UTC().Format(time.RFC3339Nano), read.query)
	deadline := read.began.Add(bound)
	ended, cut := read.awaitWaitEnd(t, st.Pool(), deadline.Add(2*time.Second))
	if !cut {
		_, told := b.calls.report(b.call)
		t.Fatalf("the boot's read of the held catch-ups still waited on the lock on %s %s after it began at %s, past the bound of %s and 2 s more; bootCallBegan was told of %q: %t (it was told of %q); log:\n%s",
			lock.what, ended.Sub(read.began), read.began.UTC().Format(time.RFC3339Nano), bound, b.call, told, b.calls.told(), b.logs)
	}
	failed := awaitLogged(t, b.logs, "legion daemon stopping", "legion daemon started", ended.Add(bootEndGuard))
	lock.rollback(t)
	b.calls.requireBound(t, heldCatchUpsRestoreCall, heldCatchUpsRestoreBound(bound))
	b.requireFailedAt(t, ended, deadline, failed, "list waiting notices: ")
}

// A stop of the daemon while the restore of the held catch-ups waits ends the boot at once: the
// restore's bound is a child of the daemon's context, which the stop cancels. The restore keeps its
// production bound, bootTimeout once it holds a connection, so its deadline is more than 20 s off
// when the test stops the daemon, while the read waits on the outbox the test holds locked; run
// must return nil within 5 s, having stopped its boot short, never started, and needed none of its
// stop's budget, and the read must no longer wait on the lock the test still holds. The restore's
// report must give its context the deadline pg.BoundAfterAcquire gives it with bootTimeout
// (heldCatchUpsRestoreBound).
//
// The control: the restore on a context the stop does not end, which waits out its bound and fails
// the stop's 5 s guard; or on a bound bootCallBegan is not told of, which fails the report.
//
//nolint:paralleltest // it holds run to return within 5 s of the stop, a window of real time that the load of the package's parallel tests could push it past.
func TestBootBudgetAStopWhileTheHeldCatchUpReadWaitsEndsTheBootAtOnce(t *testing.T) {
	cfg, st := heldCatchUpBoot(t)
	rt := &reconcileTakesLock{Runtime: fake.NewRuntime(), lock: newLockOnCall(t)}
	o := heldCatchUpOverrides(rt)
	calls := recordBootCalls(&o)
	cancel, done, logs := runLogging(t, cfg, o)

	lock := rt.lock.hold(t, st.Pool().Config(), done, logs, "the table outbox", outboxLock)
	read := awaitWaiter(t, st.Pool(), done, logs, "the boot's read of the held catch-ups", heldCatchUpsRead, lock)
	stopDuringBootCall(t, calls, heldCatchUpsRestoreCall, heldCatchUpsRestoreBound(bootTimeout), cancel, done, logs)
	if waits, err := read.stillWaits(testwait.Context(t), st.Pool()); err != nil {
		t.Fatalf("read whether the boot's read of the held catch-ups still waits on the outbox's lock: %v", err)
	} else if waits {
		t.Errorf("the boot's read of the held catch-ups still waits on the outbox's lock after the daemon stopped: the stop did not end it")
	}
}

// A stop of the daemon during a call of the boot's claim steps ends the boot at once: each call's
// bound is a child of starting, which the stop cancels. Each subtest keeps the production bound,
// bootCallBound, so the call's deadline is more than 20 s off when the test stops the daemon, while
// the call waits: a suspension that waits on its context in the runtime (stallingRuntime's
// stallsSuspend), and a write of a claim the restore repairs, which waits on the row lock the test
// holds. run must return nil within 5 s, having stopped its boot short, never started, and needed
// none of its stop's budget; the call's report must give it bootCallBound; and the write must no
// longer wait on the lock the test still holds.
//
// The control: a call on a context the stop does not end fails the stop's 5 s guard; a call on a
// bound bootCallBegan is not told of fails its report.
//
//nolint:paralleltest // each subtest holds run to return within 5 s of the stop, a window of real time that the load of the package's parallel tests could push it past.
func TestBootBudgetAStopDuringAClaimStepEndsTheBootAtOnce(t *testing.T) {
	t.Run("suspension", func(t *testing.T) {
		cfg := testConfig(t)
		taker := seedSessionTakers(t, cfg, "LEGION-901")[0]
		rt := newStallingRuntime(t, fake.NewRuntime(), false)
		rt.stallsSuspend.Store(true)
		o := fakeRuntime(rt, &built{})
		calls := recordBootCalls(&o)
		cancel, done, logs := runLogging(t, cfg, o)

		if entered := receiveBeforeReturn(t, "the boot's suspension of "+string(taker)+" to wait in the runtime", rt.entered, done, logs); entered != taker {
			t.Fatalf("the suspension of %s waits in the runtime, want the boot's suspension of %s", entered, taker)
		}
		stopDuringBootCall(t, calls, suspendCall(taker), bootCallBound(context.Background()), cancel, done, logs)
	})
	t.Run("restore write", func(t *testing.T) {
		cfg := testConfig(t)
		token := seedUnfinishedLaunches(t, cfg, "LEGION-2")[0]
		st := openTestStore(t, cfg)
		lock := holdClaimRows(t, st.Pool().Config(), token)[0]
		o := fakeRuntime(fake.NewRuntime(), &built{})
		calls := recordBootCalls(&o)
		cancel, done, logs := runLogging(t, cfg, o)

		write := awaitWaiter(t, st.Pool(), done, logs, "the restore's write of "+string(token), "%", lock)
		stopDuringBootCall(t, calls, restoreWriteCall(token), bootCallBound(context.Background()), cancel, done, logs)
		if waits, err := write.stillWaits(testwait.Context(t), st.Pool()); err != nil {
			t.Fatalf("read whether the restore's write of %s still waits on the test's lock: %v", token, err)
		} else if waits {
			t.Errorf("the restore's write of %s still waits on the test's lock after the daemon stopped: the stop did not end it", token)
		}
	})
}

// No single fixed budget covers two or more of the boot's claim steps, nor a loop over claims:
// each call has a bound of its own. In each subtest two calls each take hold, more than half of one
// bound and less than all of it, so each ends inside its own bound and the two together outlast
// one; the daemon must start, the two calls must have run one after the other, each waiting its
// whole hold, and each call's report must give it its bound.
//
//   - two suspensions, at the production scale: the session-conflict loop suspends two claims,
//     each of which waits 18 s (three fifths of bootTimeout) in the runtime on its context
//     (heldSuspend), so the two pass 30 s together, each inside its own bootCallBound; the second
//     must end more than bootTimeout after the first began, as heldSuspend times them.
//   - two restore writes, at the production scale: the restore's loop writes two claims it
//     repairs, one after the other (supervisor.restore's PutClaim), each held on a row lock of the
//     test's for 18 s, well inside its own bootCallBound (28 s), so the two together outlast one
//     budget of bootTimeout.
//   - two restore writes, at the seam's scale (bootCall 5 s, hold 3 s): the same loop, each write
//     held on a row lock of the test's.
//   - two steps, at the seam's scale: holdRecordedSessions' insert waits on the test's uncommitted
//     claim_sessions row of a name it inserts (TestARestoredClaimTakesNoSessionBeforeTheBootHoldsIt's
//     seed), then the restore's write waits on the test's row lock of the claim it repairs.
//
// In the three subtests whose calls wait on the test's locks, the second call's statement must
// begin only after the test let the first go, both moments read off the server's clock
// (requireBeganAfterLetGo): with holdEachWrite's check that each still waited on its lock just
// before the test let it go, that proves the two calls ran one after the other and each waited the
// whole hold, more than one bound together. holdEachWrite reads which lock a call waits on from
// the transaction pg_blocking_pids names, so no subtest needs an order of the claims.
//
// The control: one budget around both calls, or a fixed budget around the loop even with a bound
// of its own on each call. The second call meets that budget's deadline, the boot fails, and the
// subtest fails with run's error, a deadline that names the second call (`put claim <token>: …`
// for a restore write); a call with no bound of its own fails its report.
func TestBootBudgetEachCallOfALoopOrAStepHasItsOwnBound(t *testing.T) {
	t.Parallel()
	var rows sync.WaitGroup
	defer rows.Wait()
	run := func(name string, body func(*testing.T)) {
		rows.Go(func() { t.Run(name, body) })
	}
	run("two suspensions", func(t *testing.T) {
		hold := bootTimeout * 3 / 5
		cfg := testConfig(t)
		takers := seedSessionTakers(t, cfg, "LEGION-901", "LEGION-902")
		clock := clocktest.New(time.Now())
		rt := &heldSuspend{Runtime: fake.NewRuntime(), clock: clock, hold: hold, waiting: make(chan struct{}, len(takers)), ended: make(chan runtimeCallEnded, 8)}
		o := fakeRuntime(rt, &built{})
		o.bootClaimClock = clock
		calls := recordBootCalls(&o)
		cancel, done, logs := runLogging(t, cfg, o)

		for range takers {
			select {
			case <-rt.waiting:
			case err := <-done:
				t.Fatalf("run returned %v before both suspensions reached the runtime; log:\n%s", err, logs)
			case <-testwait.Context(t).Done():
				t.Fatalf("not all suspensions reached the runtime; log:\n%s", logs)
			}
			now := clock.Now()
			requireBootTimers(t, clock, now.Add(hold), now.Add(bootCallBound(context.Background())))
			clock.Advance(hold)
		}

		awaitStarted(t, done, logs)
		var ended []runtimeCallEnded
		for len(ended) < len(takers) {
			select {
			case e := <-rt.ended:
				ended = append(ended, e)
			default:
				t.Fatalf("%d of the %d suspensions reached the runtime before the daemon said it started; log:\n%s", len(ended), len(takers), logs)
			}
		}
		slices.SortFunc(ended, func(a, b runtimeCallEnded) int { return a.began.Compare(b.began) })
		for _, e := range ended {
			if e.err != nil {
				t.Errorf("the suspension of %s ended with %v after %s, want it to end inside its own bound",
					e.claim, e.err, e.returned.Sub(e.began))
			}
		}
		if took := ended[1].returned.Sub(ended[0].began); took <= bootTimeout {
			t.Errorf("the second suspension (of %s) ended %s after the first (of %s) began, want more than bootTimeout (%s)",
				ended[1].claim, took, ended[0].claim, bootTimeout)
		}
		if ended[1].began.Before(ended[0].returned) {
			t.Errorf("the suspension of %s began before the suspension of %s returned", ended[1].claim, ended[0].claim)
		}
		for _, taker := range takers {
			calls.requireBound(t, suspendCall(taker), bootCallBound(context.Background()))
		}
		stopRun(t, cancel, done, logs, stopHangGuard(stopBudget))
	})
	run("two restore writes at the production scale", func(t *testing.T) {
		hold := bootTimeout * 3 / 5
		cfg := testConfig(t)
		tokens := seedUnfinishedLaunches(t, cfg, "LEGION-2", "LEGION-3")
		st := openTestStore(t, cfg)
		locks := holdClaimRows(t, st.Pool().Config(), tokens...)
		o := fakeRuntime(fake.NewRuntime(), &built{})
		clock := clocktest.New(time.Now())
		o.bootClaimClock = clock
		calls := recordBootCalls(&o)
		cancel, done, logs := runLogging(t, cfg, o)

		writes := holdEachWrite(t, st.Pool(), done, logs, clock, bootCallBound(context.Background()), hold, locks...)
		awaitStarted(t, done, logs)
		requireBeganAfterLetGo(t, writes[0], writes[1])
		for _, token := range tokens {
			calls.requireBound(t, restoreWriteCall(token), bootCallBound(context.Background()))
		}
		stopRun(t, cancel, done, logs, stopHangGuard(stopBudget))
	})
	run("two restore writes", func(t *testing.T) {
		const bound, hold = 5 * time.Second, 3 * time.Second
		cfg := testConfig(t)
		tokens := seedUnfinishedLaunches(t, cfg, "LEGION-2", "LEGION-3")
		st := openTestStore(t, cfg)
		locks := holdClaimRows(t, st.Pool().Config(), tokens...)
		o := fakeRuntime(fake.NewRuntime(), &built{})
		o.bootCall = bound
		clock := clocktest.New(time.Now())
		o.bootClaimClock = clock
		calls := recordBootCalls(&o)
		cancel, done, logs := runLogging(t, cfg, o)

		writes := holdEachWrite(t, st.Pool(), done, logs, clock, bound, hold, locks...)
		awaitStarted(t, done, logs)
		requireBeganAfterLetGo(t, writes[0], writes[1])
		for _, token := range tokens {
			calls.requireBound(t, restoreWriteCall(token), bound)
		}
		stopRun(t, cancel, done, logs, stopHangGuard(stopBudget))
	})
	run("two steps", func(t *testing.T) {
		const bound, hold = 5 * time.Second, 3 * time.Second
		cfg := testConfig(t)
		launch := seedUnfinishedLaunches(t, cfg, "LEGION-2")[0]
		st := openTestStore(t, cfg)
		names := holdUnheldName(t, cfg, st)
		row := holdClaimRows(t, st.Pool().Config(), launch)[0]
		o := fakeRuntime(fake.NewRuntime(), &built{})
		o.bootCall = bound
		clock := clocktest.New(time.Now())
		o.bootClaimClock = clock
		calls := recordBootCalls(&o)
		cancel, done, logs := runLogging(t, cfg, o)

		steps := holdEachWrite(t, st.Pool(), done, logs, clock, bound, hold, names, row)
		awaitStarted(t, done, logs)
		if steps[0].waiter.lock != names {
			t.Errorf("the first call of the boot to wait on the test's locks waited on %s, want holdRecordedSessions' insert waiting on %s", steps[0].waiter.lock.what, names.what)
		}
		requireBeganAfterLetGo(t, steps[0], steps[1])
		calls.requireBound(t, holdRecordedSessionsCall, bound)
		calls.requireBound(t, restoreWriteCall(launch), bound)
		stopRun(t, cancel, done, logs, stopHangGuard(stopBudget))
	})
}

func requireBootTimers(t *testing.T, clock *clocktest.Fake, want ...time.Time) {
	t.Helper()
	if armed := clock.Armed(); !slices.EqualFunc(armed, want, time.Time.Equal) {
		t.Fatalf("boot timers armed for %v, want %v", armed, want)
	}
}

const bootEndGuard = 5 * time.Second

const (
	activityUnreadLine  = "supervise: the activity report of the process being let go could not be read; its end records no report"
	deliveryUnsavedLine = "supervise: the pending delivery is still not written"
)

const activityRead = "%select activity_at, activity_background, activity_background_since, activity_kinds from claims%"

type lockOnCall struct {
	asked  chan struct{}
	taken  chan struct{}
	ended  context.Context
	called atomic.Bool
}

func newLockOnCall(t *testing.T) *lockOnCall {
	return &lockOnCall{asked: make(chan struct{}, 1), taken: make(chan struct{}), ended: testwait.Context(t)}
}

func (l *lockOnCall) take() {
	if !l.called.CompareAndSwap(false, true) {
		return
	}
	l.asked <- struct{}{}
	select {
	case <-l.taken:
	case <-l.ended.Done():
	}
}

func (l *lockOnCall) hold(t *testing.T, poolConfig *pgxpool.Config, done <-chan error, logs *syncBuffer, what, statement string, args ...any) *testLock {
	t.Helper()
	receiveBeforeReturn(t, "the boot's ask for the lock on "+what, l.asked, done, logs)
	lock := holdLock(t, poolConfig, what, statement, args...)
	close(l.taken)
	return lock
}

type rowRuntime struct {
	*stallingRuntime
	method string
	claim  claim.Token
	lock   *lockOnCall
	began  chan time.Time
	ended  chan runtimeCallEnded
	called atomic.Bool
}

func newRowRuntime(t *testing.T, base *fake.Runtime, method string, token claim.Token, lock *lockOnCall) *rowRuntime {
	t.Helper()
	return &rowRuntime{stallingRuntime: newStallingRuntime(t, base, false), method: method, claim: token, lock: lock,
		began: make(chan time.Time, 1), ended: make(chan runtimeCallEnded, 1)}
}

func (r *rowRuntime) Release(ctx context.Context, known runtime.Known) error {
	if r.rowCall("Release", known.Claim) {
		if err := r.heldCall(ctx, "release", known.Claim); err != nil {
			return err
		}
	}
	return r.Runtime.Release(ctx, known)
}

func (r *rowRuntime) Suspend(ctx context.Context, loc runtime.Locator) error {
	if r.rowCall("Suspend", loc.Claim) {
		if err := r.heldCall(ctx, "suspend", loc.Claim); err != nil {
			return err
		}
	}
	return r.Runtime.Suspend(ctx, loc)
}

func (r *rowRuntime) rowCall(method string, token claim.Token) bool {
	if method != r.method || token != r.claim {
		return false
	}
	return r.called.CompareAndSwap(false, true)
}

func (r *rowRuntime) heldCall(ctx context.Context, call string, token claim.Token) error {
	began := time.Now()
	r.began <- began
	if r.lock != nil {
		r.lock.take()
		return nil
	}
	deadline, _ := ctx.Deadline()
	err := r.stall(ctx, call, token)
	r.ended <- runtimeCallEnded{claim: token, began: began, returned: time.Now(), deadline: deadline, err: err}
	return err
}

type rowBoot struct {
	cancel context.CancelFunc
	done   chan error
	logs   *syncBuffer
	calls  *bootCallRecorder
	call   string
	bound  time.Duration
}

func bootRow(t *testing.T, cfg config.Config, o overrides, call string, bound time.Duration) rowBoot {
	t.Helper()
	o.bootCall = bound
	calls := recordBootCalls(&o)
	cancel, done, logs := runLogging(t, cfg, o)
	return rowBoot{cancel: cancel, done: done, logs: logs, calls: calls, call: call, bound: bound}
}

func (b rowBoot) statementEnd(t *testing.T, pool *store.Pool, what, like string, lock *testLock) time.Time {
	t.Helper()
	w := awaitWaiter(t, pool, b.done, b.logs, what, like, lock)
	t.Logf("%s waits on the lock on %s from %s: %s", what, lock.what, w.began.UTC().Format(time.RFC3339Nano), w.query)
	ended, cut := w.awaitWaitEnd(t, pool, w.began.Add(b.bound+2*time.Second))
	if !cut {
		_, told := b.calls.report(b.call)
		t.Fatalf("%s still waited on the lock on %s %s after it began at %s, past the bound of %s and 2 s more; bootCallBegan was told of %q: %t (it was told of %q); log:\n%s",
			what, lock.what, ended.Sub(w.began), w.began.UTC().Format(time.RFC3339Nano), b.bound, b.call, told, b.calls.told(), b.logs)
	}
	return ended
}

func (b rowBoot) runtimeCallEnd(t *testing.T, rt *rowRuntime, what string) runtimeCallEnded {
	t.Helper()
	began := receiveBeforeReturn(t, what+" to begin", rt.began, b.done, b.logs)
	t.Logf("%s began at %s and waits in the runtime on its context", what, began.UTC().Format(time.RFC3339Nano))
	guard := time.NewTimer(time.Until(began.Add(b.bound + 2*time.Second)))
	defer guard.Stop()
	select {
	case ended := <-rt.ended:
		return ended
	case <-guard.C:
	}
	_, told := b.calls.report(b.call)
	t.Fatalf("%s still waited on its context %s after it began at %s, past the bound of %s and 2 s more; bootCallBegan was told of %q: %t (it was told of %q); log:\n%s",
		what, time.Since(began), began.UTC().Format(time.RFC3339Nano), b.bound, b.call, told, b.calls.told(), b.logs)
	return runtimeCallEnded{}
}

func (b rowBoot) requireEndedAt(t *testing.T, ended, deadline time.Time) {
	t.Helper()
	if ended.Before(deadline.Add(-500*time.Millisecond)) || ended.After(deadline.Add(1500*time.Millisecond)) {
		t.Errorf("the operation the row blocked ended at %s, want within half a second before and a second and a half after the deadline of %q, %s",
			ended.UTC().Format(time.RFC3339Nano), b.call, deadline.UTC().Format(time.RFC3339Nano))
	}
}

func (b rowBoot) requireFailedAtBound(t *testing.T, ended time.Time, lock *testLock, failure ...string) bootCallReport {
	t.Helper()
	failed := awaitLogged(t, b.logs, "legion daemon stopping", "legion daemon started", ended.Add(bootEndGuard))
	if lock != nil {
		lock.rollback(t)
	}
	report, told := b.calls.requireBound(t, b.call, b.bound)
	if !told {
		t.FailNow()
	}
	b.requireFailedAt(t, ended, report.deadline, failed, failure...)
	return report
}

func (b rowBoot) requireFailedAt(t *testing.T, ended, deadline, failed time.Time, failure ...string) {
	t.Helper()
	b.requireEndedAt(t, ended, deadline)
	if failed.After(deadline.Add(2500 * time.Millisecond)) {
		t.Errorf("the boot failed at %s, more than 2.5 s after the deadline of %q, %s",
			failed.UTC().Format(time.RFC3339Nano), b.call, deadline.UTC().Format(time.RFC3339Nano))
	}
	err := testwait.Receive(t, "the daemon to exit", b.done)
	holds := err != nil && errors.Is(err, context.DeadlineExceeded)
	for _, text := range failure {
		holds = holds && strings.Contains(err.Error(), text)
	}
	if !holds {
		t.Errorf("run = %v, want the boot failed at the deadline of %q, with an error that holds %q", err, b.call, failure)
	}
	if line := logLine(b.logs.String(), "legion daemon started"); line != "" {
		t.Errorf("a daemon whose call %q did not answer said it started: %s", b.call, line)
	}
}

func (b rowBoot) requireWarnedAtBound(t *testing.T, pool *store.Pool, lock *testLock) {
	t.Helper()
	ended := b.statementEnd(t, pool, "settle's write of the pending delivery", "%insert into pending_task_deliveries%", lock)
	warned := awaitLogged(t, b.logs, deliveryUnsavedLine, "", ended.Add(bootEndGuard))
	report, told := b.calls.requireBound(t, b.call, b.bound)
	if !told {
		t.FailNow()
	}
	b.requireEndedAt(t, ended, report.deadline)
	if warned.After(report.deadline.Add(1500 * time.Millisecond)) {
		t.Errorf("the daemon logged %q at %s, more than 1.5 s after the deadline of %q, %s",
			deliveryUnsavedLine, warned.UTC().Format(time.RFC3339Nano), b.call, report.deadline.UTC().Format(time.RFC3339Nano))
	}
	lock.rollback(t)
	awaitStarted(t, b.done, b.logs)
}

func awaitLogged(t *testing.T, logs *syncBuffer, msg, instead string, until time.Time) time.Time {
	t.Helper()
	tick := time.NewTicker(lockPoll)
	defer tick.Stop()
	for {
		log := logs.String()
		if line := logLine(log, msg); line != "" {
			return lineTime(t, line)
		}
		if instead != "" {
			if line := logLine(log, instead); line != "" {
				t.Fatalf("the daemon logged %q before %q: %s; log:\n%s", instead, msg, line, log)
			}
		}
		if time.Now().After(until) {
			t.Fatalf("the daemon had not logged %q by %s; log:\n%s", msg, until.UTC().Format(time.RFC3339Nano), log)
		}
		<-tick.C
	}
}

func requireLoggedBefore(t *testing.T, log, msg, later string) {
	t.Helper()
	at, before := strings.Index(log, `"msg":"`+msg+`"`), strings.Index(log, `"msg":"`+later+`"`)
	if at < 0 || before < 0 || at > before {
		t.Errorf("the log holds no line %q before its line %q:\n%s", msg, later, log)
	}
}

func workflowRowBoot(t *testing.T, cfg config.Config, st *store.Store, call string, bound time.Duration, what, statement string) (rowBoot, *testLock) {
	t.Helper()
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	taking := newLockOnCall(t)
	o.supervising = func(*supervisor, func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		taking.take()
	}
	b := bootRow(t, cfg, o, call, bound)
	return b, taking.hold(t, st.Pool().Config(), b.done, b.logs, what, statement)
}

func openPause(t *testing.T, st *store.Store, cfg config.Config) int64 {
	t.Helper()
	var id int64
	if err := st.Pool().QueryRow(context.Background(), `insert into project_pauses (project, began_at, by_kind, reason)
		values ($1, $2, 'operator', 'the model provider is down') returning id`, cfg.Project, time.Now().UTC().Add(-time.Hour)).Scan(&id); err != nil {
		t.Fatalf("pause %s: %v", cfg.Project, err)
	}
	return id
}

func switchedBackController(t *testing.T, cfg *config.Config) (claim.Token, *fake.Runtime) {
	t.Helper()
	cfg.ControllerLaunch = config.ControllerLaunchDaemon
	rt := fake.NewRuntime()
	var record built
	o := fakeRuntime(rt, &record)
	o.orphanSweep = 50 * time.Millisecond
	d := startDaemon(t, *cfg, o)
	token := claim.ControllerToken(claimProjectOf(t, *cfg))
	registeredLaunch(t, d, &record, controllerLaunched(t, rt, token), "ses_pod")
	d.stop()
	rebindHeldPorts(t, cfg)
	cfg.ControllerLaunch = config.ControllerLaunchOperator
	return token, rt
}

func stoppedController(token claim.Token) string {
	return "stop " + string(token) + ", the controller an earlier boot under controller: daemon launched"
}

func retiredSwitchedBackController(t *testing.T, cfg *config.Config) claim.Token {
	t.Helper()
	cfg.ControllerLaunch = config.ControllerLaunchDaemon
	rt := fake.NewRuntime()
	var record built
	o := fakeRuntime(rt, &record)
	o.orphanSweep = 50 * time.Millisecond
	d := startDaemon(t, *cfg, o)
	token := claim.ControllerToken(claimProjectOf(t, *cfg))
	registeredLaunch(t, d, &record, controllerLaunched(t, rt, token), "ses_pod")
	if status, body := d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil, true); status != http.StatusOK {
		t.Fatalf("stop the controller's claim = %d; body %s", status, body)
	}
	d.stop()
	rebindHeldPorts(t, cfg)
	cfg.ControllerLaunch = config.ControllerLaunchOperator
	return token
}

func suspendedTaker(token claim.Token) string {
	return "suspend " + string(token) + ", which records the "
}

func pendTask(t *testing.T, st *store.Store, token claim.Token, d supervise.Delivery) {
	t.Helper()
	if err := st.PutDelivery(context.Background(), token, d); err != nil {
		t.Fatalf("store the pending task of %s: %v", token, err)
	}
}

func confirmedTask() supervise.Delivery {
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	return supervise.Delivery{ID: "outbox:41", Task: "Implement the change.", Phase: phase.Implementing, Generation: 1,
		QueuedAt: at, DeliveredAt: at, MarkedBy: "outbox:41", Prompted: true, ConfirmedAt: at, Ran: true}
}

const taskNews = `{"task":"Implement the change."}`

func acknowledgedNewsTask() supervise.Delivery {
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	return supervise.Delivery{ID: "outbox:42", Task: "Implement the change.", Phase: phase.Implementing, Generation: 1,
		QueuedAt: at, DeliveredAt: at, MarkedBy: "outbox:42", Prompted: true, News: []byte(taskNews), Carried: []byte(taskNews)}
}

const pendingTaskLock = "select 1 from pending_task_deliveries where claim_token = $1 for update"

func requireStored(t *testing.T, st *store.Store, token claim.Token, state supervise.ClaimState, by supervise.SuspendSource) {
	t.Helper()
	var stored, source string
	if err := st.Pool().QueryRow(testwait.Context(t), `select state, coalesce(suspended_by, '') from claims where token = $1`,
		string(token)).Scan(&stored, &source); err != nil {
		t.Fatalf("read the stored claim %s: %v", token, err)
	}
	if supervise.ClaimState(stored) != state || supervise.SuspendSource(source) != by {
		t.Errorf("the store holds %s %s, suspended by %q, want %s, suspended by %q", token, stored, source, state, by)
	}
}

// Each dependency call of the boot's claim steps has a bound of its own, and a call that does not
// answer ends at that bound and fails the boot with its own error. This is the inventory of those
// calls, one subtest (a row) for each: 1-7, 7a-7e, 8, 9, 10, 11a-11e and 12, each of which boots
// its own daemon, lets every call before its row's answer, and makes that one call not answer, a
// Postgres statement waiting on a lock the test holds (lockwaittest.Waiting and pg_blocking_pids
// naming the test's own transaction) or a runtime call waiting on its context. Each reads the
// call's deadline from bootCallBegan — rows 7b-7e and 11b-11e, the store calls inside a Handle,
// read the Handle's own, row 7a's or 11a's — requires it to be the row's bootCall after the moment
// its context was made, and measures the blocked operation's own end against it, apart from the
// daemon's stop:
//
//   - rows 1-7, 7a-7d, 8-10 and 11a-11d keep their lock until the boot has failed: the operation
//     ends within half a second before and a second and a half after its deadline, the boot fails
//     no later than two and a half seconds after it with the row's error, a deadline, and the
//     daemon never says it started; rows 7c and 11c also read that the let-go logged its activity
//     read's failure before the boot failed on the claim write that met the passed deadline;
//   - rows 7e and 11e, whose write only logs its failure: the write ends at the Handle's deadline
//     and the warning that the delivery is still not written comes no later than a second and a
//     half after it, with the lock still held; once the test lets the lock go, the daemon starts;
//   - row 12: the boot's suspension of a claim recording a name it does not hold asks the store no
//     hold (supervise.SuspendSessionNotHeld), so with claim_sessions locked in share mode, which
//     that ask's insert waits on and no read does, the daemon starts within twice bootCall of the
//     suspension's start, with the claim stored suspended by the operator.
//
// Rows 1-7, 7a, 8-10, 11a and 12 set bootCall to 5 s; rows 7b-7e and 11b-11e to 2 s, less than
// half the store's own claim-write bound (5 s), so an end inside those windows is the Handle's
// bound, never the store's or its retry. Every wait is guarded: a statement or runtime call still
// waiting bootCall and 2 s after it began fails its row there.
//
// A row whose lock is taken inside an earlier call (lockOnCall), at an earlier call's start, or
// before run, says in its comment why no write of the boot between that moment and the row's call
// touches what it locks.
//
// The control: a boot whose claim steps share one budget of bootTimeout (bootBudget), with no call
// bootCallBegan is told of, and whose suspensions ask the hold. Every row fails: its call has no
// report, and its operation still waits at its guard (a statement or runtime call on the shared
// budget, or a store call inside a Handle on the store's own 5 s bound); row 12's ask waits on the
// lock through Machine.write's own two bounds, past twice bootCall.
//
//nolint:paralleltest // each row holds its blocked call to end within half a second before and a second and a half after its bound, and the boot's failure to within two and a half seconds of it, windows of real time that the load of the package's parallel tests could push it past. Its rows run beside each other while it holds those tests back: each boots a daemon of its own, on a database, a port and a state directory of its own, and spends most of its time waiting out its bound on the test's lock or a runtime call.
func TestBootBudgetEachClaimStepCallEndsAtItsOwnBound(t *testing.T) {
	const bound, inside = 5 * time.Second, 2 * time.Second
	for _, row := range []struct {
		row, name string
		run       func(t *testing.T)
	}{
		{"1", "pause read", func(t *testing.T) {
			cfg := workflowConfig(t, workflowNATS(t))
			st := openTestStore(t, cfg)
			b, lock := workflowRowBoot(t, cfg, st, pauseReadCall, bound, "the table project_pauses", "lock table project_pauses in access exclusive mode")
			ended := b.statementEnd(t, st.Pool(), "the boot's read of the project's pause", "%from project_pauses%", lock)
			b.requireFailedAtBound(t, ended, lock, "read whether the project is paused: ")
		}},
		{"2", "start stopped resume clocks", func(t *testing.T) {
			cfg := workflowConfig(t, workflowNATS(t))
			st := openTestStore(t, cfg)
			b, lock := workflowRowBoot(t, cfg, st, startStoppedResumeClocksCall, bound, "the table pod_resumes", "lock table pod_resumes in access exclusive mode")
			ended := b.statementEnd(t, st.Pool(), "the boot's start of the stopped resume clocks", "%update pod_resumes set clock_at%", lock)
			b.requireFailedAtBound(t, ended, lock, "start the stopped stuck clocks of ")
		}},
		{"3", "hold recorded sessions", func(t *testing.T) {
			cfg := testConfig(t)
			st := openTestStore(t, cfg)
			lock := holdUnheldName(t, cfg, st)
			b := bootRow(t, cfg, fakeRuntime(fake.NewRuntime(), &built{}), holdRecordedSessionsCall, bound)
			ended := b.statementEnd(t, st.Pool(), "holdRecordedSessions' insert", "%insert into claim_sessions%", lock)
			b.requireFailedAtBound(t, ended, lock, "hold the session names claims of ")
		}},
		{"4", "restore write", func(t *testing.T) {
			cfg := testConfig(t)
			token := seedUnfinishedLaunches(t, cfg, "LEGION-2")[0]
			st := openTestStore(t, cfg)
			lock := holdClaimRows(t, st.Pool().Config(), token)[0]
			b := bootRow(t, cfg, fakeRuntime(fake.NewRuntime(), &built{}), restoreWriteCall(token), bound)
			ended := b.statementEnd(t, st.Pool(), "the restore's write of "+string(token), "%", lock)
			b.requireFailedAtBound(t, ended, lock, "put claim "+string(token)+": ")
		}},
		{"5", "ask live pause stops", func(t *testing.T) {
			cfg := workflowConfig(t, workflowNATS(t))
			project, issue := claimProjectOf(t, cfg), cfg.Project+"-901"
			putClaim(t, cfg, earlierBootClaim(project, projectTokens(t, project)(issue, claim.RoleImplementer), issue, "ses_live", supervise.StateIdle, 1))
			st := openTestStore(t, cfg)
			pause := openPause(t, st, cfg)
			b, lock := workflowRowBoot(t, cfg, st, askLivePauseStopsCall, bound, "the table project_pause_stops", "lock table project_pause_stops in access exclusive mode")
			ended := b.statementEnd(t, st.Pool(), "the boot's ask of the live claims' stops", "%from project_pause_stops where pause_id = $1 and claim = $2%", lock)
			b.requireFailedAtBound(t, ended, lock, fmt.Sprintf("ask the stops of pause %d: ", pause))
		}},
		{"6", "expedite pause stops", func(t *testing.T) {
			cfg := workflowConfig(t, workflowNATS(t))
			st := openTestStore(t, cfg)
			pause := openPause(t, st, cfg)
			b, lock := workflowRowBoot(t, cfg, st, expeditePauseStopsCall, bound, "the table outbox", "lock table outbox in access exclusive mode")
			ended := b.statementEnd(t, st.Pool(), "the boot's expedite of the pause's stops", "%update outbox set next_at = $2%", lock)
			b.requireFailedAtBound(t, ended, lock, fmt.Sprintf("ask the stops of pause %d: make the stops of pause %d due: ", pause, pause))
		}},
		{"7", "read controller claim", func(t *testing.T) {
			cfg := testConfig(t)
			token := retiredSwitchedBackController(t, &cfg)
			st := openTestStore(t, cfg)
			taking := newLockOnCall(t)
			o := fakeRuntime(fake.NewRuntime(), &built{})
			o.bootCallBegan = func(call string, _, _ time.Time) {
				if call == holdRecordedSessionsCall {
					taking.take()
				}
			}
			b := bootRow(t, cfg, o, readControllerClaimCall, bound)
			lock := taking.hold(t, st.Pool().Config(), b.done, b.logs, "the table pending_task_deliveries", "lock table pending_task_deliveries in access exclusive mode")
			ended := b.statementEnd(t, st.Pool(), "the boot's read of the retired "+string(token),
				"%select c.token, c.project, c.tree, c.issue, c.role, %", lock)
			b.requireFailedAtBound(t, ended, lock, "read "+string(token)+", the controller an earlier boot under controller: daemon may have launched: ")
		}},
		{"7a", "stop controller", func(t *testing.T) {
			cfg := testConfig(t)
			token, base := switchedBackController(t, &cfg)
			rt := newRowRuntime(t, base, "Release", token, nil)
			b := bootRow(t, cfg, fakeRuntime(rt, &built{}), stopControllerCall(token), bound)
			ended := b.runtimeCallEnd(t, rt, "the release of "+string(token))
			report := b.requireFailedAtBound(t, ended.returned, nil, stoppedController(token), "release "+string(token)+": ")
			if !ended.deadline.Equal(report.deadline) {
				t.Errorf("the release of %s was given until %s, want the deadline bootCallBegan reported, %s",
					token, ended.deadline.UTC().Format(time.RFC3339Nano), report.deadline.UTC().Format(time.RFC3339Nano))
			}
		}},
		{"7b", "stop controller claim write", func(t *testing.T) {
			cfg := testConfig(t)
			token, base := switchedBackController(t, &cfg)
			st := openTestStore(t, cfg)
			rt := newRowRuntime(t, base, "Release", token, newLockOnCall(t))
			b := bootRow(t, cfg, fakeRuntime(rt, &built{}), stopControllerCall(token), inside)
			lock := rt.lock.hold(t, st.Pool().Config(), b.done, b.logs, "the row of "+string(token), "select 1 from claims where token = $1 for update", string(token))
			ended := b.statementEnd(t, st.Pool(), "the write of the retired "+string(token), "%", lock)
			b.requireFailedAtBound(t, ended, lock, stoppedController(token))
		}},
		{"7c", "stop controller activity read", func(t *testing.T) {
			cfg := testConfig(t)
			token, base := switchedBackController(t, &cfg)
			st := openTestStore(t, cfg)
			rt := newRowRuntime(t, base, "Release", token, newLockOnCall(t))
			b := bootRow(t, cfg, fakeRuntime(rt, &built{}), stopControllerCall(token), inside)
			lock := rt.lock.hold(t, st.Pool().Config(), b.done, b.logs, "the table claims", "lock table claims in access exclusive mode")
			ended := b.statementEnd(t, st.Pool(), "the stop's read of the activity of "+string(token), activityRead, lock)
			b.requireFailedAtBound(t, ended, lock, stoppedController(token), "put claim "+string(token))
			requireLoggedBefore(t, b.logs.String(), activityUnreadLine, "legion daemon stopping")
		}},
		{"7d", "stop controller task retirement", func(t *testing.T) {
			cfg := testConfig(t)
			token, base := switchedBackController(t, &cfg)
			st := openTestStore(t, cfg)
			pendTask(t, st, token, confirmedTask())
			lock := holdLock(t, st.Pool().Config(), "the pending task of "+string(token), pendingTaskLock, string(token))
			b := bootRow(t, cfg, fakeRuntime(base, &built{}), stopControllerCall(token), inside)
			ended := b.statementEnd(t, st.Pool(), "settle's retirement of the confirmed task of "+string(token), "%delete from pending_task_deliveries%", lock)
			b.requireFailedAtBound(t, ended, lock, stoppedController(token))
		}},
		{"7e", "stop controller pending delivery write", func(t *testing.T) {
			cfg := testConfig(t)
			token, base := switchedBackController(t, &cfg)
			st := openTestStore(t, cfg)
			pendTask(t, st, token, acknowledgedNewsTask())
			rt := newRowRuntime(t, base, "Release", token, newLockOnCall(t))
			b := bootRow(t, cfg, fakeRuntime(rt, &built{}), stopControllerCall(token), inside)
			lock := rt.lock.hold(t, st.Pool().Config(), b.done, b.logs, "the pending task of "+string(token), pendingTaskLock, string(token))
			b.requireWarnedAtBound(t, st.Pool(), lock)
			requireStored(t, st, token, supervise.StateRetired, "")
			stopRun(t, b.cancel, b.done, b.logs, stopHangGuard(stopBudget))
		}},
		{"8", "read controller record", func(t *testing.T) {
			cfg := testConfig(t)
			token, base := switchedBackController(t, &cfg)
			st := openTestStore(t, cfg)
			rt := newRowRuntime(t, base, "Release", token, newLockOnCall(t))
			b := bootRow(t, cfg, fakeRuntime(rt, &built{}), readControllerRecordCall, bound)
			lock := rt.lock.hold(t, st.Pool().Config(), b.done, b.logs, "the table controllers", "lock table controllers in access exclusive mode")
			ended := b.statementEnd(t, st.Pool(), "the boot's read of the controller record", "%from controllers where project = $1%", lock)
			b.requireFailedAtBound(t, ended, lock, "read the controller record to end the registration of "+string(token))
		}},
		{"9", "mint controller", func(t *testing.T) {
			cfg := testConfig(t)
			token, base := switchedBackController(t, &cfg)
			st := openTestStore(t, cfg)
			rt := newRowRuntime(t, base, "Release", token, newLockOnCall(t))
			b := bootRow(t, cfg, fakeRuntime(rt, &built{}), mintControllerCall, bound)
			lock := rt.lock.hold(t, st.Pool().Config(), b.done, b.logs, "the controller record", "select 1 from controllers where project = $1 for update", claimProjectOf(t, cfg))
			ended := b.statementEnd(t, st.Pool(), "the boot's mint of the controller record", "%insert into controllers%", lock)
			b.requireFailedAtBound(t, ended, lock, "end the registration of "+string(token)+", the controller")
		}},
		{"10", "read session conflicts", func(t *testing.T) {
			cfg := testConfig(t)
			token, base := switchedBackController(t, &cfg)
			st := openTestStore(t, cfg)
			rt := newRowRuntime(t, base, "Release", token, newLockOnCall(t))
			b := bootRow(t, cfg, fakeRuntime(rt, &built{}), readSessionConflictsCall, bound)
			lock := rt.lock.hold(t, st.Pool().Config(), b.done, b.logs, "the table claim_sessions", "lock table claim_sessions in access exclusive mode")
			ended := b.statementEnd(t, st.Pool(), "the boot's read of the session conflicts", "%cross join lateral (select claim from claim_sessions h%", lock)
			b.requireFailedAtBound(t, ended, lock, "read the session names claims of "+claimProjectOf(t, cfg)+" record without holding them: ")
		}},
		{"11a", "suspend", func(t *testing.T) {
			cfg := testConfig(t)
			taker := seedSessionTakers(t, cfg, "LEGION-901")[0]
			rt := newRowRuntime(t, fake.NewRuntime(), "Suspend", taker, nil)
			b := bootRow(t, cfg, fakeRuntime(rt, &built{}), suspendCall(taker), bound)
			ended := b.runtimeCallEnd(t, rt, "the suspension of "+string(taker))
			report := b.requireFailedAtBound(t, ended.returned, nil, suspendedTaker(taker), "suspend "+string(taker)+": ")
			if !ended.deadline.Equal(report.deadline) {
				t.Errorf("the suspension of %s was given until %s, want the deadline bootCallBegan reported, %s",
					taker, ended.deadline.UTC().Format(time.RFC3339Nano), report.deadline.UTC().Format(time.RFC3339Nano))
			}
		}},
		{"11b", "suspension claim write", func(t *testing.T) {
			cfg := testConfig(t)
			taker := seedSessionTakers(t, cfg, "LEGION-901")[0]
			st := openTestStore(t, cfg)
			rt := newRowRuntime(t, fake.NewRuntime(), "Suspend", taker, newLockOnCall(t))
			b := bootRow(t, cfg, fakeRuntime(rt, &built{}), suspendCall(taker), inside)
			lock := rt.lock.hold(t, st.Pool().Config(), b.done, b.logs, "the row of "+string(taker), "select 1 from claims where token = $1 for update", string(taker))
			ended := b.statementEnd(t, st.Pool(), "the write of the suspended "+string(taker), "%", lock)
			b.requireFailedAtBound(t, ended, lock, suspendedTaker(taker))
		}},
		{"11c", "suspension activity read", func(t *testing.T) {
			cfg := testConfig(t)
			taker := seedSessionTakers(t, cfg, "LEGION-901")[0]
			st := openTestStore(t, cfg)
			rt := newRowRuntime(t, fake.NewRuntime(), "Suspend", taker, newLockOnCall(t))
			b := bootRow(t, cfg, fakeRuntime(rt, &built{}), suspendCall(taker), inside)
			lock := rt.lock.hold(t, st.Pool().Config(), b.done, b.logs, "the table claims", "lock table claims in access exclusive mode")
			ended := b.statementEnd(t, st.Pool(), "the suspension's read of the activity of "+string(taker), activityRead, lock)
			b.requireFailedAtBound(t, ended, lock, suspendedTaker(taker), "put claim "+string(taker))
			requireLoggedBefore(t, b.logs.String(), activityUnreadLine, "legion daemon stopping")
		}},
		{"11d", "suspension task retirement", func(t *testing.T) {
			cfg := testConfig(t)
			taker := seedSessionTakers(t, cfg, "LEGION-901")[0]
			st := openTestStore(t, cfg)
			pendTask(t, st, taker, confirmedTask())
			lock := holdLock(t, st.Pool().Config(), "the pending task of "+string(taker), pendingTaskLock, string(taker))
			b := bootRow(t, cfg, fakeRuntime(fake.NewRuntime(), &built{}), suspendCall(taker), inside)
			ended := b.statementEnd(t, st.Pool(), "settle's retirement of the confirmed task of "+string(taker), "%delete from pending_task_deliveries%", lock)
			b.requireFailedAtBound(t, ended, lock, suspendedTaker(taker))
		}},
		{"11e", "suspension pending delivery write", func(t *testing.T) {
			cfg := testConfig(t)
			taker := seedSessionTakers(t, cfg, "LEGION-901")[0]
			st := openTestStore(t, cfg)
			pendTask(t, st, taker, acknowledgedNewsTask())
			rt := newRowRuntime(t, fake.NewRuntime(), "Suspend", taker, newLockOnCall(t))
			b := bootRow(t, cfg, fakeRuntime(rt, &built{}), suspendCall(taker), inside)
			lock := rt.lock.hold(t, st.Pool().Config(), b.done, b.logs, "the pending task of "+string(taker), pendingTaskLock, string(taker))
			b.requireWarnedAtBound(t, st.Pool(), lock)
			requireStored(t, st, taker, supervise.StateSuspended, supervise.SuspendedByOperator)
			stopRun(t, b.cancel, b.done, b.logs, stopHangGuard(stopBudget))
		}},
		{"12", "suspension clean stop ask", func(t *testing.T) {
			cfg := testConfig(t)
			taker := seedSessionTakers(t, cfg, "LEGION-901")[0]
			st := openTestStore(t, cfg)
			rt := newRowRuntime(t, fake.NewRuntime(), "Suspend", taker, newLockOnCall(t))
			b := bootRow(t, cfg, fakeRuntime(rt, &built{}), suspendCall(taker), bound)
			lock := rt.lock.hold(t, st.Pool().Config(), b.done, b.logs, "the table claim_sessions", "lock table claim_sessions in share mode")
			began := receiveBeforeReturn(t, "the boot's suspension of "+string(taker)+" to begin", rt.began, b.done, b.logs)
			until := began.Add(2 * bound)
			ctx := testwait.Context(t)
			var asked lockWaiter
			var asks bool
			tick := time.NewTicker(lockPoll)
			defer tick.Stop()
			for logLine(b.logs.String(), "legion daemon started") == "" {
				if !asks {
					w, ok, err := waiterOn(ctx, st.Pool(), "%insert into claim_sessions%", lock)
					if err != nil {
						t.Fatalf("read whether the clean stop's ask of the hold waits on the claim_sessions lock: %v", err)
					}
					if asked, asks = w, ok; asks {
						t.Logf("the clean stop's ask of the hold waits on the claim_sessions lock from %s: %s", w.began.UTC().Format(time.RFC3339Nano), w.query)
					}
				}
				if time.Now().After(until) {
					t.Fatalf("the daemon had not said it started %s after the boot's suspension of %s began at %s; the clean stop's ask of the hold (HoldSessions) waited on the claim_sessions lock: %t (from %s); log:\n%s",
						2*bound, taker, began.UTC().Format(time.RFC3339Nano), asks, asked.began.UTC().Format(time.RFC3339Nano), b.logs)
				}
				select {
				case err := <-b.done:
					t.Fatalf("run returned %v before the daemon said it started; log:\n%s", err, b.logs)
				case <-tick.C:
				}
			}
			if started := lineTime(t, logLine(b.logs.String(), "legion daemon started")); started.After(until) {
				t.Errorf("the daemon said it started at %s, more than %s after the boot's suspension of %s began at %s",
					started.UTC().Format(time.RFC3339Nano), 2*bound, taker, began.UTC().Format(time.RFC3339Nano))
			}
			if asks {
				t.Errorf("the boot's suspension of %s, which records a name it does not hold, asked the store a hold: %s waited on the claim_sessions lock from %s",
					taker, asked.query, asked.began.UTC().Format(time.RFC3339Nano))
			}
			requireStored(t, st, taker, supervise.StateSuspended, supervise.SuspendedByOperator)
			b.calls.requireBound(t, b.call, b.bound)
			lock.rollback(t)
			stopRun(t, b.cancel, b.done, b.logs, stopHangGuard(stopBudget))
		}},
	} {
		t.Run(row.row+" "+row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}
