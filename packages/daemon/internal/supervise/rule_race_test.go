package supervise

import (
	"errors"
	"testing"
)

func TestAnOperatorSuspendRacingARuleResumeIsHeldAcrossTheLaunch(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	suspendedBy(h, SuspendedByDaemon)
	h.must(RequestRuleResume{Claim: testToken, Reason: "it owns its issue's phase"})
	h.wantState(StateLaunching)

	if err := h.handle(RequestSuspend{Claim: testToken, Reason: "the operator suspended it", By: SuspendedByOperator}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("operator suspend during launch = %v, want ErrSuspendHeld", err)
	}
	if claim := h.claim(); !claim.SuspensionHeld || claim.SuspensionHeldBy != SuspendedByOperator {
		t.Fatalf("the launching claim reports %+v, want the operator's suspension held", claim)
	}
	h.connect()
	h.register()
	h.must(RequestReady{Claim: testToken, Generation: h.generation(), Session: session})
	h.wantState(StateSuspended)
	if claim := h.claim(); claim.SuspendedBy != SuspendedByOperator {
		t.Fatalf("the claim records %q, want the operator", claim.SuspendedBy)
	}
	h.wantCalls("Resume", 1)
	h.wantCalls("Suspend", 2)
}

func TestASuspensionThatIsNeverHeldIsRefusedByALaunchThatIsNotReady(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	suspendedBy(h, SuspendedByDaemon)
	h.must(RequestRuleResume{Claim: testToken, Reason: "it owns its issue's phase"})
	h.wantState(StateLaunching)

	err := h.handle(RequestSuspend{Claim: testToken, Reason: "a fresh session was asked for",
		By: SuspendedByOperator, NeverHold: true})

	var refused *RefusedError
	if !errors.As(err, &refused) || refused.State != StateLaunching {
		t.Fatalf("the suspension returned %v, want a refusal naming %s", err, StateLaunching)
	}
	if claim := h.claim(); claim.SuspensionHeld {
		t.Fatalf("the launching claim reports %+v, want nothing held for its launch", claim)
	}

	h.connect()
	h.register()
	h.must(RequestReady{Claim: testToken, Generation: h.generation(), Session: session})

	h.wantState(StateReady)
	h.wantCalls("Suspend", 1)
}
