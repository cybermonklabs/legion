package supervise

import (
	"errors"
	"testing"
)

func TestASuspensionThatHoldsTakesOverAPausesHeldStopAndKeepsItThroughTheResume(t *testing.T) {
	t.Parallel()
	for _, by := range []SuspendSource{SuspendedByOperator, SuspendedByController} {
		t.Run(string(by), func(t *testing.T) {
			h, flag, stops := pauseHarness(t, queuedClaim())
			h.reach(StateWorking)
			flag.set(7)
			if err := h.handle(pauseStop(h.token, 7)); !errors.Is(err, ErrSuspendHeld) {
				t.Fatalf("the pause's stop of an agent in a turn = %v, want it held", err)
			}
			if err := h.handle(RequestSuspend{Claim: h.token, By: by, Reason: string(by) + " suspended it"}); !errors.Is(err, ErrSuspendHeld) {
				t.Fatalf("the %s's suspension of the agent the pause holds = %v, want it held", by, err)
			}
			if pause, held := h.heldPause(); !held || pause != 0 {
				t.Fatalf("after the %s's suspension the hold names pause %d (held %v), want the %s's own hold, naming no pause", by, pause, held, by)
			}
			if got := h.claim().SuspensionHeldBy; got != by {
				t.Fatalf("the hold is %q's, want the %s's", got, by)
			}

			flag.set(0)
			h.must(ResumePause{Claim: h.token, Pause: 7})

			if _, held := h.heldPause(); !held {
				t.Fatalf("the project's resume dropped the %s's hold", by)
			}
			h.must(StreamTurnEnd{Claim: h.token})
			if got := h.claim(); got.State != StateSuspended || got.SuspendedBy != by {
				t.Fatalf("the claim is %s by %q at its turn's end, want it suspended by the %s", got.State, got.SuspendedBy, by)
			}
			stops.wantStops(t)
		})
	}
}

func TestAClaimWhoseOperatorsHoldIsLiftedWhileThePauseStandsDoesNotStart(t *testing.T) {
	t.Parallel()
	c := wakeClaim(testToken, StateSuspended)
	c.SuspendedBy = SuspendedByReleased
	h, flag, stops := pauseHarness(t, c, pacedDeps(wakeRate))
	h.start(c)
	flag.set(7)

	h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator, Reason: "the operator suspended it"})
	if got := h.claim(); got.State != StateSuspended || got.SuspendedBy != SuspendedByOperator {
		t.Fatalf("the claim is %s by %q after the operator's suspension, want suspended by the operator", got.State, got.SuspendedBy)
	}

	h.must(RequestResume{Claim: h.token, By: SuspendedByOperator})

	h.wantStarts(h.token, 0)
	h.advance(0)
	h.wantStarts(h.token, 0)
	if got := h.claim(); got.State != StateSuspended || got.SuspendedBy != SuspendedByReleased {
		t.Fatalf("the claim is %s by %q, want it suspended as released, its agent stopped again for the pause", got.State, got.SuspendedBy)
	}
	stops.wantStops(t, stopCall{stop: PauseStop{Pause: 7, LaunchOwed: true}, landed: true})
}
