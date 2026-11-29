package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The names bootCallBegan is told the boot's bounded calls by (plan.bootCallContext), one for each
// row of the boot's calls table the tests here read; restoreWriteCall and suspendCall name the
// calls made once for each claim.
const (
	heldCatchUpsRestoreCall  = "restore held catch-ups"
	holdRecordedSessionsCall = "hold recorded sessions"
)

// restoreWriteCall is the name of the restore's write of the claim token (supervisor.restore).
func restoreWriteCall(token claim.Token) string { return "restore write " + string(token) }

// suspendCall is the name of the boot's suspension of the claim token (suspendSessionConflicts).
func suspendCall(token claim.Token) string { return "suspend " + string(token) }

// boundSlack is how far the bound a call was given may be from the one a test expects: the
// moment bootCallContext reads the clock and the deadline context.WithTimeout sets are a few
// instructions apart, so 10 ms is far more than they differ by and far less than any other bound
// differs from the one expected.
const boundSlack = 10 * time.Millisecond

// heldCatchUpsRead is the restore's read of the held catch-ups (record.Store.WaitingNotices) as a
// LIKE pattern on its text, as TestBootBudgetAFailingReadOfHeldCatchUpsStillFailsTheBoot finds it.
const heldCatchUpsRead = "%next_at > $2 and split_part(issue%"

// bootCallReport is what bootCallBegan was told of one bounded call of the boot: the moment its
// context was made and that context's deadline.
type bootCallReport struct {
	began, deadline time.Time
}

// bound is the bound the call was given.
func (r bootCallReport) bound() time.Duration { return r.deadline.Sub(r.began) }

// bootCallRecorder is a daemon's overrides.bootCallBegan (recordBootCalls): it keeps, by name, the
// first report of each bounded call of the boot, so a test reads each call's bound from what the
// daemon made rather than from when a statement began.
type bootCallRecorder struct {
	mu    sync.Mutex
	calls map[string]bootCallReport
	names []string
}

// recordBootCalls makes o's bootCallBegan a recorder of its own, and answers it.
func recordBootCalls(o *overrides) *bootCallRecorder {
	r := &bootCallRecorder{calls: map[string]bootCallReport{}}
	o.bootCallBegan = r.began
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

// report is the first report of call, and whether there was one.
func (r *bootCallRecorder) report(call string) (bootCallReport, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	report, told := r.calls[call]
	return report, told
}

// told is every call reported so far, in the order they were reported, for a failure's text.
func (r *bootCallRecorder) told() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.names)
}

// requireBound fails t unless call was reported with a deadline bound after the moment its
// context was made, to within boundSlack: a call that got another bound, or none (no report),
// fails even where it ended at the deadline it was given. It answers the report and whether there
// was one.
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

// runtimeCallEnded is how one runtime call a test's wrapper held ended: the claim it was for, when
// it began and returned, the deadline of the context it was given and its error.
type runtimeCallEnded struct {
	claim                     claim.Token
	began, returned, deadline time.Time
	err                       error
}

// heldSuspend is the fake runtime whose every Suspend first waits hold on the call's context, as
// a Sandbox suspension waits out its pod's termination grace, and then suspends as the fake does.
// It tells how each call ended on ended, while ended has room, as timedBootReconcile tells of its
// reconciliation.
type heldSuspend struct {
	*fake.Runtime
	hold  time.Duration
	ended chan runtimeCallEnded
}

func (r *heldSuspend) Suspend(ctx context.Context, loc runtime.Locator) error {
	began := time.Now()
	deadline, _ := ctx.Deadline()
	timer := time.NewTimer(r.hold)
	var err error
	select {
	case <-timer.C:
		err = r.Runtime.Suspend(ctx, loc)
	case <-ctx.Done():
		timer.Stop()
		err = ctx.Err()
	}
	select {
	case r.ended <- runtimeCallEnded{claim: loc.Claim, began: began, returned: time.Now(), deadline: deadline, err: err}:
	default:
	}
	return err
}

// bootFailedAt is the moment the boot failed: the time of the `legion daemon stopping` line
// supervision.halt writes once a failed start halts the daemon. The line is written as the boot
// fails, so a test reads it off the log rather than off when run returned, which waits for the
// stop too.
func bootFailedAt(t *testing.T, log string) time.Time {
	t.Helper()
	line := logLine(log, "legion daemon stopping")
	if line == "" {
		t.Fatalf("the daemon never logged that it is stopping; log:\n%s", log)
	}
	var entry struct {
		Time time.Time `json:"time"`
	}
	if err := json.Unmarshal([]byte(line), &entry); err != nil || entry.Time.IsZero() {
		t.Fatalf("read the time of the line %s: %v", line, err)
	}
	return entry.Time
}

// awaitWaitEnd asks every lockPoll whether w still waits on the lock it waited on, which the test
// still holds, and answers the first moment it found that it no longer did. It gives up at until,
// answering false: the statement still waited then.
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
			t.Fatalf("the statement %q still waited on the lock on %s at the test binary's deadline", w.query, w.lock.what)
		}
	}
}

// rollback lets the lock go by rolling its transaction back.
func (l *testLock) rollback(t *testing.T) {
	t.Helper()
	if err := l.tx.Rollback(testwait.Context(t)); err != nil {
		t.Fatalf("let the lock on %s go: %v", l.what, err)
	}
}

// awaitOutboxLock waits for rt's boot orphan reconciliation to lock the outbox, and answers that
// lock as one the test holds, rolled back when the test ends. A daemon that returns first fails
// the test with the error run returned, and so does the test binary's deadline.
func awaitOutboxLock(t *testing.T, rt *outboxLockedAtBootReconcile, done <-chan error, logs *syncBuffer) *testLock {
	t.Helper()
	ctx := testwait.Context(t)
	var lock outboxLock
	select {
	case lock = <-rt.locked:
	case err := <-done:
		t.Fatalf("run returned %v before its boot reconciled orphans; log:\n%s", err, logs)
	case <-ctx.Done():
		t.Fatalf("the boot never reconciled orphans; log:\n%s", logs)
	}
	if lock.err != nil {
		t.Fatalf("lock the outbox against the boot's read of the held catch-ups: %v", lock.err)
	}
	t.Cleanup(func() { _ = lock.tx.Rollback(context.Background()) })
	l := &testLock{what: "the outbox", tx: lock.tx}
	if err := lock.tx.QueryRow(ctx, "select pg_backend_pid()").Scan(&l.pid); err != nil {
		t.Fatalf("read the backend that holds the outbox's lock: %v", err)
	}
	return l
}

// receiveBeforeReturn is one receive from ch, what the test waits for. A daemon that returns first
// fails the test with the error run returned, and so does the test binary's deadline.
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

// seedSessionTakers stores, in cfg's project, a claim idle on the session ses_held, which the
// claim_sessions table holds for it, and for each of issues a claim idle with a tmux process
// recorded (earlierBootClaim) that records the same session without holding it, as a daemon from
// before the hold let it register. The boot's session-conflict step suspends each of those
// claims, one after the other, and leaves the holder as it was
// (TestABootHoldsWhatARolledBackDaemonRecorded). It answers the suspended claims' tokens, in the
// order of issues.
func seedSessionTakers(t *testing.T, cfg config.Config, issues ...string) []claim.Token {
	t.Helper()
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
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

// stopDuringBootCall stops the daemon, as SIGTERM does, while the boot's call named call waits,
// and holds the stop to what a stop during a boot step must be: run returns nil within 5 s, its
// log says the daemon stopped its boot short, never that it started, and the stop needed none of
// its budget. Before the stop it checks that the call's deadline, as bootCallBegan reported it,
// is at least 20 s away, so a call that ignored the stop could not reach its deadline inside the
// stop's 5 s; a call with no report does not stop the test there, which notes it and stops the
// daemon all the same. After the stop it requires the report, with the call's bound bound
// (requireBound).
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

// The restore of the catch-ups the previous daemon left held has a bound of its own, and a read of
// them that does not answer fails the boot at that bound
// (dispatch://INFRA-6261/spec#b-r-restore-tests). The test sets the bound to 5 s (bootCall) and
// holds the outbox locked from the boot's orphan reconciliation on (outboxLockedAtBootReconcile),
// so the restore's read (record.Store.WaitingNotices) waits on that lock in Postgres. It keeps the
// lock until the read has ended and never cancels the read itself: the read must end at the
// restore's deadline, as bootCallBegan reported it, within half a second before and a second and
// a half after, and the boot must fail no later than two and a half seconds after it, by the
// `legion daemon stopping` line's time, with the read's error. The read's start and end are read
// from PostgreSQL (pg_stat_activity.query_start, pg_blocking_pids), apart from the daemon's stop.
//
// The control: the restore on #5912's fixed bootTimeout, or on no bound bootCallBegan is told of.
// The read still waits 2 s past bootCall after its start, or the restore has no report, and the
// test fails there.
func TestBootBudgetAHeldCatchUpReadThatDoesNotAnswerFailsTheBootAtTheRestoresBound(t *testing.T) {
	t.Parallel()
	const bound = 5 * time.Second
	cfg, st, _ := heldCatchUpBoot(t)
	rt := &outboxLockedAtBootReconcile{Runtime: fake.NewRuntime(), pool: st.Pool(), taking: testwait.Context(t), locked: make(chan outboxLock, 1)}
	o := heldCatchUpOverrides(t, rt)
	o.bootCall = bound
	calls := recordBootCalls(&o)
	_, done, logs := runLogging(t, cfg, o)

	lock := awaitOutboxLock(t, rt, done, logs)
	read := awaitWaiter(t, st.Pool(), done, logs, "the boot's read of the held catch-ups", heldCatchUpsRead, lock)
	ended, cut := read.awaitWaitEnd(t, st.Pool(), read.began.Add(bound+2*time.Second))
	if !cut {
		_, told := calls.report(heldCatchUpsRestoreCall)
		t.Fatalf("the boot's read of the held catch-ups still waited on the outbox's lock %s after it began at %s, past its bound of %s and 2 s more; bootCallBegan was told of the restore: %t (it was told of %q); log:\n%s",
			ended.Sub(read.began), read.began.UTC().Format(time.RFC3339Nano), bound, told, calls.told(), logs)
	}
	lock.rollback(t)
	report, told := calls.requireBound(t, heldCatchUpsRestoreCall, bound)
	if !told {
		t.FailNow()
	}
	if ended.Before(report.deadline.Add(-500*time.Millisecond)) || ended.After(report.deadline.Add(1500*time.Millisecond)) {
		t.Errorf("the boot's read of the held catch-ups ended its wait at %s, want within half a second before and a second and a half after the restore's deadline, %s",
			ended.UTC().Format(time.RFC3339Nano), report.deadline.UTC().Format(time.RFC3339Nano))
	}

	err := testwait.Receive(t, "the daemon to exit", done)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "list waiting notices: ") {
		t.Errorf("run = %v, want the boot failed by the read of the held catch-ups at its deadline", err)
	}
	log := logs.String()
	if failed := bootFailedAt(t, log); failed.After(report.deadline.Add(2500 * time.Millisecond)) {
		t.Errorf("the boot failed at %s, more than 2.5 s after the restore's deadline, %s",
			failed.UTC().Format(time.RFC3339Nano), report.deadline.UTC().Format(time.RFC3339Nano))
	}
	if line := logLine(log, "legion daemon started"); line != "" {
		t.Errorf("a daemon whose read of the held catch-ups did not answer said it started: %s", line)
	}
}

// A stop of the daemon while the restore of the held catch-ups waits ends the boot at once: the
// restore's bound is a child of the daemon's context, which the stop cancels
// (dispatch://INFRA-6261/spec#b-r-restore-tests). The restore keeps its production bound,
// bootTimeout, so its deadline is more than 20 s off when the test stops the daemon, while the read
// waits on the outbox the test holds locked; run must return nil within 5 s, having stopped its
// boot short, never started, and needed none of its stop's budget, and the read must no longer wait
// on the lock the test still holds. The restore's report must give it bootTimeout.
//
// The control: the restore on a context the stop does not end, which waits out its 30 s and fails
// the stop's 5 s guard; or on a bound bootCallBegan is not told of, which fails the report.
func TestBootBudgetAStopWhileTheHeldCatchUpReadWaitsEndsTheBootAtOnce(t *testing.T) {
	t.Parallel()
	cfg, st, _ := heldCatchUpBoot(t)
	rt := &outboxLockedAtBootReconcile{Runtime: fake.NewRuntime(), pool: st.Pool(), taking: testwait.Context(t), locked: make(chan outboxLock, 1)}
	o := heldCatchUpOverrides(t, rt)
	calls := recordBootCalls(&o)
	cancel, done, logs := runLogging(t, cfg, o)

	lock := awaitOutboxLock(t, rt, done, logs)
	read := awaitWaiter(t, st.Pool(), done, logs, "the boot's read of the held catch-ups", heldCatchUpsRead, lock)
	stopDuringBootCall(t, calls, heldCatchUpsRestoreCall, bootTimeout, cancel, done, logs)
	if waits, err := read.stillWaits(testwait.Context(t), st.Pool()); err != nil {
		t.Fatalf("read whether the boot's read of the held catch-ups still waits on the outbox's lock: %v", err)
	} else if waits {
		t.Errorf("the boot's read of the held catch-ups still waits on the outbox's lock after the daemon stopped: the stop did not end it")
	}
}

// A stop of the daemon during a call of the boot's claim steps ends the boot at once: each call's
// bound is a child of starting, which the stop cancels (dispatch://INFRA-6261/spec#b-r-claim-tests).
// Each subtest keeps the production bound, bootCallBound, so the call's deadline is more than 20 s
// off when the test stops the daemon, while the call waits: a suspension that waits on its context
// in the runtime (stallingRuntime's stallsSuspend), and a write of a claim the restore repairs,
// which waits on the row lock the test holds. run must return nil within 5 s, having stopped its
// boot short, never started, and needed none of its stop's budget; the call's report must give it
// bootCallBound; and the write must no longer wait on the lock the test still holds.
//
// The control: a call on a context the stop does not end fails the stop's 5 s guard; a call on a
// bound bootCallBegan is not told of fails its report.
func TestBootBudgetAStopDuringAClaimStepEndsTheBootAtOnce(t *testing.T) {
	t.Parallel()
	t.Run("suspension", func(t *testing.T) {
		t.Parallel()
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
		stopDuringBootCall(t, calls, suspendCall(taker), bootCallBound, cancel, done, logs)
	})
	t.Run("restore write", func(t *testing.T) {
		t.Parallel()
		cfg := testConfig(t)
		token := seedUnfinishedLaunches(t, cfg, "LEGION-2")[0]
		st := openTestStore(t, cfg)
		lock := holdClaimRows(t, st.Pool().Config(), token)[0]
		o := fakeRuntime(fake.NewRuntime(), &built{})
		calls := recordBootCalls(&o)
		cancel, done, logs := runLogging(t, cfg, o)

		write := awaitWaiter(t, st.Pool(), done, logs, "the restore's write of "+string(token), "%", lock)
		stopDuringBootCall(t, calls, restoreWriteCall(token), bootCallBound, cancel, done, logs)
		if waits, err := write.stillWaits(testwait.Context(t), st.Pool()); err != nil {
			t.Fatalf("read whether the restore's write of %s still waits on the test's lock: %v", token, err)
		} else if waits {
			t.Errorf("the restore's write of %s still waits on the test's lock after the daemon stopped: the stop did not end it", token)
		}
	})
}

// No single fixed budget covers two or more of the boot's claim steps, nor a loop over claims:
// each call has a bound of its own (dispatch://INFRA-6261/spec#b-r-claim-steps). In each subtest
// two calls each take hold, more than half of one bound and less than all of it, so each ends
// inside its own bound and the two together outlast one; the daemon must start, the second call
// must end more than one bound after the first began, and each call's report must give it its
// bound.
//
//   - two suspensions, at the production scale: the session-conflict loop suspends two claims,
//     each of which waits 18 s (three fifths of bootTimeout) in the runtime on its context
//     (heldSuspend), so the two pass 30 s together, each inside its own bootCallBound.
//     TestBootBudgetClaimStepsLongerThanOneBoundTogetherStillStart holds the restore's loop at
//     that scale.
//   - two restore writes, at the seam's scale (bootCall 5 s, hold 3 s): the restore's loop writes
//     two claims, each held on a row lock of the test's.
//   - two steps, at the seam's scale: holdRecordedSessions' insert waits on the test's uncommitted
//     claim_sessions row of a name it inserts (TestARestoredClaimTakesNoSessionBeforeTheBootHoldsIt's
//     seed), then the restore's write waits on the test's row lock of the claim it repairs.
//
// The control: one budget around both calls, the shared budget the boot ran its steps on before
// this change, or a fixed budget around the loop even with a bound of its own on each call. The
// second call meets that budget's deadline, the boot fails, and the subtest fails with run's
// error; at the seam's scale, a call with no bound of its own fails its report.
func TestBootBudgetEachCallOfALoopOrAStepHasItsOwnBound(t *testing.T) {
	t.Parallel()
	t.Run("two suspensions", func(t *testing.T) {
		t.Parallel()
		const hold = bootTimeout * 3 / 5
		cfg := testConfig(t)
		takers := seedSessionTakers(t, cfg, "LEGION-901", "LEGION-902")
		rt := &heldSuspend{Runtime: fake.NewRuntime(), hold: hold, ended: make(chan runtimeCallEnded, 8)}
		o := fakeRuntime(rt, &built{})
		calls := recordBootCalls(&o)
		cancel, done, logs := runLogging(t, cfg, o)

		awaitStarted(t, done, logs)
		// Both suspensions ran inside the boot, before it said it started, so each has told how it
		// ended by now.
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
				t.Errorf("the suspension of %s, given until %s, ended with %v after %s, want it to end inside its own bound",
					e.claim, e.deadline.UTC().Format(time.RFC3339Nano), e.err, e.returned.Sub(e.began))
			}
		}
		if took := ended[1].returned.Sub(ended[0].began); took <= bootTimeout {
			t.Errorf("the second suspension (of %s) ended %s after the first (of %s) began, want more than bootTimeout (%s)",
				ended[1].claim, took, ended[0].claim, bootTimeout)
		}
		for _, taker := range takers {
			calls.requireBound(t, suspendCall(taker), bootCallBound)
		}
		stopRun(t, cancel, done, logs, stopHangGuard(stopBudget))
	})
	t.Run("two restore writes", func(t *testing.T) {
		t.Parallel()
		const bound, hold = 5 * time.Second, 3 * time.Second
		cfg := testConfig(t)
		tokens := seedUnfinishedLaunches(t, cfg, "LEGION-2", "LEGION-3")
		st := openTestStore(t, cfg)
		locks := holdClaimRows(t, st.Pool().Config(), tokens...)
		o := fakeRuntime(fake.NewRuntime(), &built{})
		o.bootCall = bound
		calls := recordBootCalls(&o)
		cancel, done, logs := runLogging(t, cfg, o)

		writes := holdEachWrite(t, st.Pool(), done, logs, hold, locks...)
		awaitStarted(t, done, logs)
		if took := writes[1].committed.Sub(writes[0].waiter.began); took <= bound {
			t.Errorf("the test let the second write (on %s) go %s after the first (on %s) began, want more than bootCall (%s)",
				writes[1].waiter.lock.what, took, writes[0].waiter.lock.what, bound)
		}
		for _, token := range tokens {
			calls.requireBound(t, restoreWriteCall(token), bound)
		}
		stopRun(t, cancel, done, logs, stopHangGuard(stopBudget))
	})
	t.Run("two steps", func(t *testing.T) {
		t.Parallel()
		const bound, hold = 5 * time.Second, 3 * time.Second
		cfg := testConfig(t)
		project, err := claim.ProjectToken(cfg.Project)
		if err != nil {
			t.Fatal(err)
		}
		waiter := projectTokens(t, project)("LEGION-913", claim.RoleImplementer)
		seedConflicts(t, cfg.PostgresDSN, project, []conflictRow{
			{waiter, "LEGION-913", "ses_waiter", "/sessions/2026-11-16T00-00-00-000Z_a-waiter.jsonl", supervise.StateIdle},
		}, "")
		launch := seedUnfinishedLaunches(t, cfg, "LEGION-2")[0]
		st := openTestStore(t, cfg)
		lockConfig := st.Pool().Config()
		// The first name holdRecordedSessions inserts for the waiting claim is its file-id, the
		// kind it takes first (store.HoldRecordedSessions), so its insert waits on this row.
		names := holdLock(t, lockConfig, "the session name a-waiter", `insert into claim_sessions (project, kind, name, claim) values ($1, 'file-id', 'a-waiter', $2)`,
			project, string(waiter))
		row := holdClaimRows(t, lockConfig, launch)[0]
		o := fakeRuntime(fake.NewRuntime(), &built{})
		o.bootCall = bound
		calls := recordBootCalls(&o)
		cancel, done, logs := runLogging(t, cfg, o)

		steps := holdEachWrite(t, st.Pool(), done, logs, hold, names, row)
		awaitStarted(t, done, logs)
		if steps[0].waiter.lock != names {
			t.Errorf("the first call of the boot to wait on the test's locks waited on %s, want holdRecordedSessions' insert waiting on %s", steps[0].waiter.lock.what, names.what)
		}
		if took := steps[1].committed.Sub(steps[0].waiter.began); took <= bound {
			t.Errorf("the test let the second call (on %s) go %s after the first (on %s) began, want more than bootCall (%s)",
				steps[1].waiter.lock.what, took, steps[0].waiter.lock.what, bound)
		}
		calls.requireBound(t, holdRecordedSessionsCall, bound)
		calls.requireBound(t, restoreWriteCall(launch), bound)
		stopRun(t, cancel, done, logs, stopHangGuard(stopBudget))
	})
}
