package supervise

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// A request made on a reading of the record is judged under the machine's lock at its first act,
// and is the record's from then on (Standing). A suspension of a ready claim whose standing no
// longer holds is refused with ErrStepLeft before anything of it acts: the claim stays ready and no
// process is stopped. One whose standing holds is decided, and the next act of the same request is
// decided too though the standing would answer false by then: a move after the request's first act
// finds the request under way. The standing is read once for the two acts beside the suspension's
// filter. A request whose reading fails is that failure, and changes nothing.
func TestARequestsStandingIsJudgedUnderTheLockAtItsFirstAct(t *testing.T) {
	t.Run("a standing that no longer holds", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		ctx := Standing(context.Background(), func(context.Context) (bool, error) { return false, nil })
		if err := h.m.Handle(ctx, RequestSuspend{Claim: testToken, By: SuspendedByOperator}); !errors.Is(err, ErrStepLeft) {
			t.Fatalf("the suspension = %v, want ErrStepLeft", err)
		}
		if got := h.claim().State; got != StateReady || len(h.calls("Suspend")) != 0 {
			t.Fatalf("the claim is %s with %d stops, want it ready and nothing stopped", got, len(h.calls("Suspend")))
		}
	})
	t.Run("a standing that holds at the first act", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		reads, holds := 0, true
		ctx := Standing(context.Background(), func(context.Context) (bool, error) { reads++; return holds, nil })
		if err := h.m.Handle(ctx, RequestSuspend{Claim: testToken, By: SuspendedByOperator}); err != nil {
			t.Fatalf("the suspension: %v", err)
		}
		holds = false
		if err := h.m.Handle(ctx, RequestResume{Claim: testToken, By: SuspendedByOperator}); err != nil {
			t.Fatalf("the resume of the same request: %v", err)
		}
		if got := h.claim().State; got != StateLaunching || reads != 2 {
			t.Fatalf("the claim is %s after %d reads, want launching after the filter's read and the lock's", got, reads)
		}
	})
	t.Run("a reading that fails", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		failed := errors.New("the record did not answer")
		ctx := Standing(context.Background(), func(context.Context) (bool, error) { return false, failed })
		if err := h.m.Handle(ctx, RequestDeliver{Claim: testToken, Task: "the task"}); !errors.Is(err, failed) {
			t.Fatalf("the delivery = %v, want the reading's failure", err)
		}
		if got := h.claim(); got.State != StateReady || got.Pending != nil {
			t.Fatalf("the claim is %s holding %+v, want it ready holding nothing", got.State, got.Pending)
		}
	})
}

// startInTheRuntime kills the idle claim's process, so its relaunch is a start in flight that
// holds the machine's lock inside the runtime's Resume until its context ends, which a
// suspension's cancel does (stopStart), or until finish lets the start run to its end.
// cut receives the context's error when the start was cut short, and dying what the
// relaunch's decision answered.
func startInTheRuntime(t *testing.T, h *harness) (finish func(), cut, dying chan error) {
	t.Helper()
	started := make(chan struct{})
	release := make(chan struct{})
	finish = sync.OnceFunc(func() { close(release) })
	t.Cleanup(finish)
	cut, dying = make(chan error, 1), make(chan error, 1)
	h.rt.OnResume = func(ctx context.Context) error {
		close(started)
		select {
		case <-ctx.Done():
			cut <- ctx.Err()
			return ctx.Err()
		case <-release:
			return nil
		}
	}
	go func() {
		dying <- h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}})
	}()
	testwait.ReceiveWithin(t, helperWait(t), "the relaunch at the runtime", "it must hold the machine's lock", started)
	return finish, cut, dying
}

// A suspension cancels a start in flight before it takes the lock (Handle), and a request refused
// for its standing cut none. A fresh session's first act on a live agent is such a suspension
// (api's suspendForFreshSession), and the start is a launch that began after the route read the
// claim.
//
//   - The step left before the suspension arrived: it is refused with ErrStepLeft while the start
//     still holds the lock, the start is not cancelled and runs to its end, and the claim records
//     the process it started.
//   - The step left after the suspension cancelled the start, between its judgment there and the
//     one under the lock, where a phase's transaction can commit: the cancel was the request's
//     first act, so the request is refused no more, the standing is read once, and the
//     suspension's row suspends the claim it left launching with no process. Refused there, the
//     claim would stay launching with nothing running behind an answer that nothing changed.
func TestARequestRefusedForItsStandingCutsNoStartInFlight(t *testing.T) {
	suspension := RequestSuspend{Claim: testToken, Reason: "the controller asked for a fresh session", By: SuspendedByController, NeverHold: true}
	t.Run("the step left before the suspension arrived", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateIdle)
		finish, cut, dying := startInTheRuntime(t, h)
		ctx := Standing(context.Background(), func(context.Context) (bool, error) { return false, nil })
		if err := h.m.Handle(ctx, suspension); !errors.Is(err, ErrStepLeft) {
			t.Fatalf("the suspension = %v, want ErrStepLeft", err)
		}
		finish()
		if err := testwait.ReceiveWithin(t, helperWait(t), "the relaunch decision", "the runtime was released", dying); err != nil {
			t.Fatalf("the relaunch answered %v, want the start run to its end", err)
		}
		select {
		case err := <-cut:
			t.Fatalf("the refused suspension cut the start in flight short (%v), want it left running", err)
		default:
		}
		if c := h.claim(); c.State != StateLaunching || c.Locator == nil || h.m.stoppedAStart() {
			t.Fatalf("the claim is %s with process %+v, want it launching with the process the start left running and no start stopped", c.State, c.Locator)
		}
	})
	t.Run("the step left after the suspension cancelled the start", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateIdle)
		_, cut, dying := startInTheRuntime(t, h)
		reads := 0
		ctx := Standing(context.Background(), func(context.Context) (bool, error) { reads++; return reads == 1, nil })
		suspended := make(chan error, 1)
		go func() { suspended <- h.m.Handle(ctx, suspension) }()
		testwait.ReceiveWithin(t, helperWait(t), "the launch cancellation", "the suspension did not cancel the start in flight", cut)
		testwait.ReceiveWithin(t, helperWait(t), "the relaunch decision", "the suspension cancelled the start", dying)
		if err := testwait.ReceiveWithin(t, helperWait(t), "the suspension decision", "the relaunch has ended", suspended); err != nil {
			t.Fatalf("the suspension that cut the start = %v after %d reads of its standing, want it decided on the check at the cancel", err, reads)
		}
		if c := h.claim(); c.State != StateSuspended || c.SuspendedBy != SuspendedByController || reads != 1 {
			t.Fatalf("the claim is %s by %q after %d reads, want it suspended by the controller on the one read made at the cancel", c.State, c.SuspendedBy, reads)
		}
	})
}
