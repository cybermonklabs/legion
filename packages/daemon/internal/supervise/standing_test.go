package supervise

import (
	"context"
	"errors"
	"testing"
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
