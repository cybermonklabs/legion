package supervise

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A request made on a reading of the record is judged at its first act (Standing). An end
// whose standing changed is refused with ErrStepLeft: the claim stays ready and no process is
// stopped. Once the end acts, the next act of the same request can start the claim even if its
// standing has changed. A failed standing read changes nothing and returns its error.
//
// The end checks standing before trying to cancel a start and again under the lock if no start
// was cancelled.
func TestARequestsStandingIsJudgedUnderTheLockAtItsFirstAct(t *testing.T) {
	t.Parallel()
	t.Run("a standing that no longer holds", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		ctx := Standing(context.Background(), func(context.Context) (bool, error) { return false, nil })
		if err := h.m.Handle(ctx, RequestEnd{Claim: testToken}); !errors.Is(err, ErrStepLeft) {
			t.Fatalf("the end = %v, want ErrStepLeft", err)
		}
		if got := h.claim().State; got != StateReady || len(h.calls("Stop")) != 0 {
			t.Fatalf("the claim is %s with %d stops, want it ready and nothing stopped", got, len(h.calls("Stop")))
		}
	})
	t.Run("a standing that holds at the first act", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		reads, holds := 0, true
		ctx := Standing(context.Background(), func(context.Context) (bool, error) { reads++; return holds, nil })
		if err := h.m.Handle(ctx, RequestEnd{Claim: testToken}); err != nil {
			t.Fatalf("the end: %v", err)
		}
		holds = false
		if err := h.m.Handle(ctx, RequestSpawn{Claim: testToken, Exempt: true}); err != nil {
			t.Fatalf("the start of the same request: %v", err)
		}
		if got := h.claim().State; got != StateLaunching || reads != 2 {
			t.Fatalf("the claim is %s after %d reads, want launching after the pre-lock and under-lock reads", got, reads)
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
// holds the machine's lock inside the runtime's Resume until an end cancels the start
// (stopStart) or finish lets it run to its end.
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

// An end can cancel a start in flight before it takes the lock (Handle). If its standing
// no longer holds, it returns ErrStepLeft without cancelling the start. If the standing
// changes after the cancel, the end completes: the cancel was its first act, and the end
// queues the claim the cancelled start left with no process.
func TestARequestRefusedForItsStandingCutsNoStartInFlight(t *testing.T) {
	t.Parallel()
	end := RequestEnd{Claim: testToken, Reason: "the tree lingers"}
	t.Run("the step left before the end arrived", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateIdle)
		finish, cut, dying := startInTheRuntime(t, h)
		ctx := Standing(context.Background(), func(context.Context) (bool, error) { return false, nil })
		if err := h.m.Handle(ctx, end); !errors.Is(err, ErrStepLeft) {
			t.Fatalf("the end = %v, want ErrStepLeft", err)
		}
		finish()
		if err := testwait.ReceiveWithin(t, helperWait(t), "the relaunch decision", "the runtime was released", dying); err != nil {
			t.Fatalf("the relaunch answered %v, want the start run to its end", err)
		}
		select {
		case err := <-cut:
			t.Fatalf("the refused end cut the start in flight short (%v), want it left running", err)
		default:
		}
		if c := h.claim(); c.State != StateLaunching || c.Locator == nil || h.m.stoppedAStart() {
			t.Fatalf("the claim is %s with process %+v, want it launching with the process the start left running and no start stopped", c.State, c.Locator)
		}
	})
	t.Run("the step left after the end cancelled the start", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateIdle)
		_, cut, dying := startInTheRuntime(t, h)
		reads := 0
		ctx := Standing(context.Background(), func(context.Context) (bool, error) { reads++; return reads == 1, nil })
		ended := make(chan error, 1)
		go func() { ended <- h.m.Handle(ctx, end) }()
		testwait.ReceiveWithin(t, helperWait(t), "the launch cancellation", "the end did not cancel the start in flight", cut)
		testwait.ReceiveWithin(t, helperWait(t), "the relaunch decision", "the end cancelled the start", dying)
		if err := testwait.ReceiveWithin(t, helperWait(t), "the end decision", "the relaunch has ended", ended); err != nil {
			t.Fatalf("the end that cut the start = %v after %d reads of its standing, want it decided on the check at the cancel", err, reads)
		}
		if c := h.claim(); c.State != StateQueued || reads != 1 {
			t.Fatalf("the claim is %s after %d reads, want it ended by the daemon on the one read made at the cancel", c.State, reads)
		}
	})
}
