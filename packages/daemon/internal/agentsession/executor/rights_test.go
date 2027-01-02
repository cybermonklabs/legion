//go:build linux

package executor

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// rightWatch records the launch right of one call: the attempt the log granted, and the row as it
// stood when the call's tool_result was sent to the log.
type rightWatch struct {
	mu       sync.Mutex
	attempt  uuid.UUID
	atResult []sessionlog.LaunchRight
}

func watchRight(t *testing.T, r *rig, call string) *rightWatch {
	t.Helper()
	ctx := testwait.Context(t)
	w := &rightWatch{}
	r.log.setAfterGrant(func(attempt uuid.UUID) {
		// The first right a Run consumes may be its generation's reaper's; only the call's own
		// right is watched.
		right, err := r.log.PG.LaunchRight(ctx, r.sid, attempt)
		if err != nil || right.Kind != "call" || right.CallID != call {
			return
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.attempt == uuid.Nil {
			w.attempt = attempt
		}
	})
	r.log.setBeforeResult(func(sid uuid.UUID, c string) {
		if sid != r.sid || c != call {
			return
		}
		attempt := w.granted()
		right, err := r.log.PG.LaunchRight(ctx, sid, attempt)
		if err != nil {
			t.Errorf("read the right %s as the result of %s was sent: %v", attempt, call, err)
		}
		w.mu.Lock()
		w.atResult = append(w.atResult, right)
		w.mu.Unlock()
	})
	return w
}

func (w *rightWatch) granted() uuid.UUID {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.attempt
}

func (w *rightWatch) seen() []sessionlog.LaunchRight {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]sessionlog.LaunchRight(nil), w.atResult...)
}

// refuseCallHandoffs makes the log refuse a call's handoff as answer(n) says, n counting from 1.
func refuseCallHandoffs(r *rig, answer func(n int32) error) *atomic.Int32 {
	var asked atomic.Int32
	r.log.setFailClose(func(reason, detail string) error {
		if reason != "handoff" || !strings.HasPrefix(detail, "call ") {
			return nil
		}
		return answer(asked.Add(1))
	})
	return &asked
}

var errHandoffRefused = errors.New("test: the log does not take this handoff")

// No result of a call reaches the log while this incarnation still holds the call's launch right
// open. The handoff Run makes is refused, or slower than closeTimeout with its commit never heard
// of, so the right is still consumed when the tool exits; the follower settles it before it sends
// the result. The right is read at the moment the result is sent, through either result door.
//
// Control: the third case is the same executor with the follower's settle turned off. Its result is
// sent while the right is still consumed, and the assertion the first two cases pass sees it.
func TestAResultIsSentOnlyOnceItsRightIsHandedOff(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		answer  func(n int32) error
		control bool
		asked   int32
	}{
		{name: "a_handoff_refused_twice", asked: 3, answer: func(n int32) error {
			if n <= 2 {
				return errHandoffRefused
			}
			return nil
		}},
		{name: "a_handoff_slower_than_close_timeout", asked: 2, answer: func(n int32) error {
			if n == 1 {
				return errHandoffRefused
			}
			return errLostAfterCommit
		}},
		{name: "control_without_the_settle", control: true, answer: func(int32) error { return errHandoffRefused }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			ctx := testwait.Context(t)
			r.e.skipResultSettle = tc.control
			w := watchRight(t, r, "one")
			asked := refuseCallHandoffs(r, tc.answer)

			r.run("one", `true`)
			if res := r.result("one"); res.Status != event.StatusOK {
				t.Fatalf("the tool did not run: %+v", res)
			}
			seen := w.seen()
			if len(seen) != 1 {
				t.Fatalf("the right was read at %d result sends; want one", len(seen))
			}
			if tc.control {
				if seen[0].State != "consumed" {
					t.Fatalf("without the settle the right read %s/%q as the result was sent; want it consumed, or this control shows nothing", seen[0].State, seen[0].ClosedReason)
				}
				return
			}
			if seen[0].State != "closed" || seen[0].ClosedReason != "handoff" {
				t.Fatalf("the right read %s/%q as the result was sent; want closed/handoff first", seen[0].State, seen[0].ClosedReason)
			}
			if n := asked.Load(); n != tc.asked {
				t.Fatalf("the log was asked for %d handoffs; want %d, the refusals and then the one it took", n, tc.asked)
			}
			s, err := r.e.settleRight(ctx, r.sid, w.granted())
			if err != nil || s.Outcome != RightHandedOff {
				t.Fatalf("settleRight answered %+v, %v; want RightHandedOff", s, err)
			}
			if s.Right.Kind != "call" || s.Right.CallID != "one" || s.Right.Epoch != r.epoch || s.Right.Seq == 0 {
				t.Fatalf("settleRight read the row %+v; want call one reserved at epoch %d", s.Right, r.epoch)
			}
			if n := asked.Load(); n != tc.asked {
				t.Fatalf("settleRight of a closed right asked the log for a handoff: %d asks, want %d", n, tc.asked)
			}
			if kept := keptCloses(r); kept != 0 {
				t.Fatalf("the executor still keeps %d closes after the right was handed off", kept)
			}
		})
	}
}

// settleRight answers from the log's row. A session with no right for the attempt is ErrNoRight.
// A right another incarnation holds open is ErrRightHeldElsewhere at once, with no close tried,
// and the follower the replacement resumes still sends the call's normal result.
func TestSettleRightClosesOnlyARightThisIncarnationHolds(t *testing.T) {
	t.Parallel()
	t.Run("no_right", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		if _, err := r.e.settleRight(testwait.Context(t), r.sid, uuid.New()); !errors.Is(err, ErrNoRight) {
			t.Fatalf("settleRight of an attempt the log never granted answered %v; want ErrNoRight", err)
		}
	})
	t.Run("a_restart_between_the_release_and_the_handoff", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		ctx := testwait.Context(t)
		w := watchRight(t, r, "one")
		asked := refuseCallHandoffs(r, func(int32) error { return errHandoffRefused })

		r.run("one", `true`)
		testwait.Eventually(t, "the tool of call one to exit", func() bool {
			rec, err := toolwrap.ReadRecord(recordPath(r.dir, r.sid, "one"))
			return err == nil && rec != nil && rec.State == toolwrap.StateExited
		})
		// The hold: the earlier incarnation's right is open, so its follower sends no result.
		if testwait.Holds(time.Second, testwait.Poll, func() bool {
			_, _, ok := r.log.result(t, r.sid, "one")
			return ok
		}) {
			t.Fatal("the result of call one was sent while its right was still open")
		}
		prior := r.e.incarnation
		_ = r.e.Close()
		r.e = r.open()
		if r.e.incarnation == prior {
			t.Fatalf("the replacement runs as incarnation %s, the same as before; this case needs a new one", prior)
		}
		before := asked.Load()
		s, err := r.e.settleRight(ctx, r.sid, w.granted())
		if !errors.Is(err, ErrRightHeldElsewhere) || s.Right.State != "consumed" || s.Right.Incarnation.String() != prior {
			t.Fatalf("settleRight of the earlier incarnation's right answered %+v, %v; want ErrRightHeldElsewhere with the consumed row", s, err)
		}
		if n := asked.Load(); n != before {
			t.Fatalf("settleRight tried %d closes of a right another incarnation holds", n-before)
		}
		if _, err := r.e.Reconcile(ctx, command.Reconcile{Session: r.sid, Epoch: r.epoch}); err != nil {
			t.Fatalf("Reconcile: %v", err)
		}
		if res := r.result("one"); res.Status != event.StatusOK {
			t.Fatalf("the replacement sent %+v for call one; want its normal result", res)
		}
	})
}

// settleRight ends with its caller's context, the close it is trying included: a caller that gives
// up mid-close is answered ErrRightOpen at once, the right stays consumed in the log, and the close
// is kept again, so a later settle still hands the right off.
//
// The handoff Run makes is refused, and the follower's settle is off, so the result is sent and
// the right is left consumed with its close kept. The settle's own handoff then answers nothing
// until its context ends.
//
// Control: the detached close settleRight used before, tryClose, holds the same cancelled caller
// for closeTimeout, which the bound on the first case catches.
func TestSettleRightEndsWithItsContext(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		detached bool
	}{
		{name: "a_cancel_mid_close"},
		{name: "control_a_detached_close", detached: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.e.skipResultSettle = true
			w := watchRight(t, r, "one")
			asked := refuseCallHandoffs(r, func(n int32) error {
				if n == 1 {
					return errHandoffRefused
				}
				return errBlockUntilDone
			})

			r.run("one", `true`)
			if res := r.result("one"); res.Status != event.StatusOK {
				t.Fatalf("the tool did not run: %+v", res)
			}
			attempt := w.granted()
			incarnation := uuid.MustParse(r.e.incarnation)
			if state := openTicketState(t, r, incarnation, attempt); state != "consumed" {
				t.Fatalf("the right of call one is %q after its handoff was refused; want consumed", state)
			}
			if kept := keptCloses(r); kept != 1 {
				t.Fatalf("the executor keeps %d closes after the refused handoff; want 1", kept)
			}

			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			time.AfterFunc(200*time.Millisecond, cancel)
			start := time.Now()
			var err error
			if tc.detached {
				c, ok := r.e.closes.takeAttempt(r.sid, attempt)
				if !ok {
					t.Fatal("the close of call one is not kept")
				}
				err = r.e.tryClose(ctx, c)
				r.e.closes.keep(c)
				r.e.closes.done(c)
			} else {
				var s RightSettlement
				s, err = r.e.settleRight(ctx, r.sid, attempt)
				if s.Right.State != "consumed" {
					t.Fatalf("settleRight read the right as %+v; want it consumed", s.Right)
				}
			}
			elapsed := time.Since(start)
			if tc.detached {
				if elapsed < closeTimeout {
					t.Fatalf("the detached close returned after %s, before closeTimeout %s (%v); this control shows nothing", elapsed, closeTimeout, err)
				}
				return
			}
			if !errors.Is(err, ErrRightOpen) {
				t.Fatalf("settleRight with its context cancelled mid-close answered %v; want ErrRightOpen", err)
			}
			if elapsed >= closeTimeout/2 {
				t.Fatalf("settleRight returned %s after its caller gave up at 200ms; want it at once", elapsed)
			}
			if n := asked.Load(); n != 2 {
				t.Fatalf("the log was asked for %d handoffs; want 2, the refused release and the settle's", n)
			}
			if state := openTicketState(t, r, incarnation, attempt); state != "consumed" {
				t.Fatalf("the right is %q after the cancelled settle; want still consumed", state)
			}
			if kept := keptCloses(r); kept != 1 {
				t.Fatalf("the executor keeps %d closes after the cancelled settle; want the close kept again", kept)
			}

			// The kept close still settles the right once the log answers.
			r.log.setFailClose(nil)
			s, err := r.e.settleRight(testwait.Context(t), r.sid, attempt)
			if err != nil || s.Outcome != RightHandedOff {
				t.Fatalf("settleRight after the log answers again: %+v, %v; want RightHandedOff", s, err)
			}
			if kept := keptCloses(r); kept != 0 {
				t.Fatalf("the executor still keeps %d closes after the handoff", kept)
			}
		})
	}
}

// A follower holds its call's result while it tries to close the call's right, and only for
// resultSettleBound: a right the log never takes would otherwise hold the turn for as long as the
// executor lives. Past the bound the result is sent with the right still consumed and its close
// kept, so the incarnation still owes evidence and the log refuses to complete a stop.
//
// Control: the same refusals with the bound set past the wait send no result in that time, so the
// result in the first case was released by the bound and by nothing else.
func TestAResultWaitsForItsRightOnlyUntilTheBound(t *testing.T) {
	t.Parallel()
	const bound = 2 * time.Second
	for _, tc := range []struct {
		name    string
		bound   time.Duration
		control bool
	}{
		{name: "a_handoff_the_log_never_takes", bound: bound},
		{name: "control_a_bound_past_the_wait", bound: time.Hour, control: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.e.resultSettleBound = tc.bound
			w := watchRight(t, r, "one")
			asked := refuseCallHandoffs(r, func(int32) error { return errHandoffRefused })

			r.run("one", `true`)
			testwait.Eventually(t, "the tool of call one to exit", func() bool {
				rec, err := toolwrap.ReadRecord(recordPath(r.dir, r.sid, "one"))
				return err == nil && rec != nil && rec.State == toolwrap.StateExited
			})
			sent := func() bool {
				_, _, ok := r.log.result(t, r.sid, "one")
				return ok
			}
			if tc.control {
				if testwait.Holds(2*bound, testwait.Poll, sent) {
					t.Fatalf("with the bound past the wait, the result was sent within %s while the log refused every handoff; this control shows nothing", 2*bound)
				}
				return
			}
			// The hold first: within the bound the result waits for the right.
			if testwait.Holds(bound/2, testwait.Poll, sent) {
				t.Fatal("the result of call one was sent before the bound while its right was open")
			}
			if res := r.result("one"); res.Status != event.StatusOK {
				t.Fatalf("the result of call one after the bound is %+v; want its normal result", res)
			}
			seen := w.seen()
			if len(seen) != 1 || seen[0].State != "consumed" {
				t.Fatalf("the right read %+v as the result was sent; want it still consumed", seen)
			}
			if n := asked.Load(); n < 2 {
				t.Fatalf("the log was asked for %d handoffs; want the release's and the follower's", n)
			}
			incarnation := uuid.MustParse(r.e.incarnation)
			if state := openTicketState(t, r, incarnation, w.granted()); state != "consumed" {
				t.Fatalf("the right of call one is %q after its result was sent; want still consumed", state)
			}
			if kept := keptCloses(r); kept != 1 {
				t.Fatalf("the executor keeps %d closes after the bound; want the right's close kept", kept)
			}
			err := r.completeStop(t, r.requestStop(t))
			if err == nil || !strings.Contains(err.Error(), "evidence") {
				t.Fatalf("completing a stop with call one's right still open answered %v; want a refusal naming the evidence still owed", err)
			}
		})
	}
}

// A right a fence discharged is settled from the log's row alone: settleRight answers
// RightDischarged, and it asks the log for no close. The right is left consumed first: the log
// refuses the handoff, and the follower's settle is off, so the result is sent and the close is
// kept. A newer boot of the same executor on the same host then fences the incarnation, which
// closes the right as discharged.
//
// Control: the same right with no fence. settleRight then tries the kept close, which the log
// refuses, and answers ErrRightOpen once its caller gives up, so the count of closes asked is able
// to see a close that settleRight should not have tried.
func TestSettleRightReadsAFencesDischarge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		fence bool
	}{
		{name: "a_host_rebooted_fence", fence: true},
		{name: "control_no_fence"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.e.skipResultSettle = true
			w := watchRight(t, r, "one")
			asked := refuseCallHandoffs(r, func(int32) error { return errHandoffRefused })

			r.run("one", `true`)
			if res := r.result("one"); res.Status != event.StatusOK {
				t.Fatalf("the tool did not run: %+v", res)
			}
			attempt := w.granted()
			incarnation := uuid.MustParse(r.e.incarnation)
			if state := openTicketState(t, r, incarnation, attempt); state != "consumed" {
				t.Fatalf("the right of call one is %q after its handoff was refused; want consumed", state)
			}
			if tc.fence {
				fenceByNewBoot(t, r)
			}
			before := asked.Load()
			ctx, cancel := context.WithTimeout(testwait.Context(t), time.Second)
			defer cancel()
			s, err := r.e.settleRight(ctx, r.sid, attempt)
			tried := asked.Load() - before
			if !tc.fence {
				if !errors.Is(err, ErrRightOpen) || tried == 0 {
					t.Fatalf("settleRight of a right no fence closed answered %+v, %v after %d closes; want ErrRightOpen after trying the close, or this control shows nothing", s, err, tried)
				}
				return
			}
			if err != nil || s.Outcome != RightDischarged || s.Right.State != "closed" || s.Right.ClosedReason != "discharged" {
				t.Fatalf("settleRight after the fence answered %+v, %v; want RightDischarged from the closed row", s, err)
			}
			if tried != 0 {
				t.Fatalf("settleRight asked the log for %d closes of a right the fence had discharged; want none", tried)
			}
		})
	}
}

// fenceByNewBoot registers a newer boot of the rig's executor on the same host, and fences the
// executor's incarnation with it under the executor's own role, as the log allows after a reboot.
func fenceByNewBoot(t *testing.T, r *rig) {
	t.Helper()
	fenceIncarnationByNewBoot(t, r, uuid.MustParse(r.e.incarnationID()))
}

// fenceIncarnationByNewBoot is fenceByNewBoot for the executor's incarnation old, which may be
// one the rig has since replaced.
func fenceIncarnationByNewBoot(t *testing.T, r *rig, old uuid.UUID) {
	t.Helper()
	ctx := testwait.Context(t)
	host := cmp.Or(r.hostRef, rigHost)
	fencer := sessionlog.OpenLoginForTest(t, ctx, r.log.PG, r.log.dsn, "agentsession_executor")
	if _, err := r.log.RegisterExecutor(ctx, sessionlog.Registration{
		Executor:    sessionlog.Executor{ID: r.e.cfg.ID, URL: "http://127.0.0.1:1", Token: "test", Incarnation: uuid.New()},
		HostRef:     host + "-2",
		Evidence:    EvidenceReaper,
		RecordDirID: uuid.New(),
	}); err != nil {
		t.Fatal(err)
	}
	fence := sessionlog.Fence{ExecutorID: r.e.cfg.ID, Incarnation: old, HostRef: host, Method: "host_rebooted", Proof: "test"}
	fenced, sessions, err := fencer.FenceExecutor(ctx, fence)
	if err != nil || fenced == 0 || !slices.Contains(sessions, r.sid) {
		t.Fatalf("the fence of incarnation %s after a new boot answered %d, %v, %v; want session %s fenced", old, fenced, sessions, err, r.sid)
	}
}

// In standalone mode (CgroupRoot ""), a launch whose toolwrap fails its exec has cloned a process
// that the reaper can neither name nor prove empty: a standalone reaper makes no call leaf. The
// Run answers at once that the call may have run, never that nothing was cloned. Nothing holds:
// no follower waits on the right. The right stays consumed, no result is written, and the
// incarnation keeps owing, so the log refuses to complete a stop.
//
// Control: the same standalone rig with a toolwrap that execs hands the right off when the tool
// runs, so the right-state check can see a right that is no longer consumed.
func TestAStandaloneLaunchWhoseExecFailsStaysOwed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		broken bool
	}{
		{name: "a_toolwrap_that_cannot_exec", broken: true},
		{name: "control_a_toolwrap_that_execs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			if r.e.cfg.CgroupRoot != "" {
				t.Fatalf("the rig runs under cgroup root %q; this case needs standalone mode", r.e.cfg.CgroupRoot)
			}
			if tc.broken {
				// Executable, but in no executable format: the exec fails inside the clone, as
				// in the reaper's TestAProgramThatFailsToExecIsNotProofNothingWasCloned.
				bad := filepath.Join(t.TempDir(), "toolwrap")
				if err := os.WriteFile(bad, []byte("\x7fthis is not an executable format\n"), 0o755); err != nil {
					t.Fatal(err)
				}
				r.e.cfg.Toolwrap = bad
			}
			w := watchRight(t, r, "one")
			ctx := testwait.Context(t)
			err := r.e.Run(ctx, r.command("one", shellArgs{Command: `true`}))
			attempt := w.granted()
			if attempt == uuid.Nil {
				t.Fatalf("the log never granted call one's right; Run answered %v", err)
			}
			incarnation := uuid.MustParse(r.e.incarnation)
			if !tc.broken {
				if err != nil {
					t.Fatalf("Run with a working toolwrap answered %v", err)
				}
				if res := r.result("one"); res.Status != event.StatusOK {
					t.Fatalf("the tool's result is %+v; want its normal result", res)
				}
				if state := openTicketState(t, r, incarnation, attempt); state != "" {
					t.Fatalf("the right of a call whose tool ran is still %q; want it handed off, or this control shows nothing", state)
				}
				if at := reaperRecord(t, r, attempt); at.State != reaper.StateStarted || at.Child.PID <= 0 || at.LeafID != 0 {
					t.Fatalf("the standalone reaper recorded the launch as %+v; want a started child in no leaf", at)
				}
				return
			}
			// The reaper's own record says why nothing can close the right: the clone was made,
			// its exec failed for the file's format, and a standalone reaper made it in no leaf.
			// An answer lost on the socket leaves no such record.
			if at := reaperRecord(t, r, attempt); at.State != reaper.StateFailed || !at.Cloned || at.LeafID != 0 || at.LeafEmpty ||
				!strings.Contains(at.ExecError, "exec format error") {
				t.Fatalf("the standalone reaper recorded the launch as %+v; want a failed clone with its exec format error, in no leaf", at)
			}
			if err == nil || errors.Is(err, ErrNoFork) || errors.Is(err, command.ErrNotStarted) {
				t.Fatalf("Run with a toolwrap that cannot exec answered %v; want a call that may have run, not one that never cloned", err)
			}
			if state := openTicketState(t, r, incarnation, attempt); state != "consumed" {
				t.Fatalf("the right of a clone the reaper cannot name or prove empty is %q; want it still consumed", state)
			}
			if _, _, ok := r.log.result(t, r.sid, "one"); ok {
				t.Fatal("a result was written for a call whose clone nothing can prove gone")
			}
			err = r.completeStop(t, r.requestStop(t))
			if err == nil || !strings.Contains(err.Error(), "evidence") {
				t.Fatalf("completing a stop with call one's right still open answered %v; want a refusal naming the evidence still owed", err)
			}
		})
	}
}

// reaperRecord is the session's reaper's own record of one attempt, read through the generation
// this executor holds.
func reaperRecord(t *testing.T, r *rig, attempt uuid.UUID) reaper.Attempt {
	t.Helper()
	gen := r.e.currentGeneration(r.sid)
	if gen == nil {
		t.Fatal("the executor holds no generation of the session")
	}
	at, err := attemptIn(gen.launcher, attempt)
	if err != nil {
		t.Fatalf("read the reaper's record of attempt %s: %v", attempt, err)
	}
	return at
}
