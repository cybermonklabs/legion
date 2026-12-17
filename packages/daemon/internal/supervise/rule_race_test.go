package supervise

import (
	"errors"
	"testing"
)

// A daemon's suspend can arrive after a phase start's RequestRuleResume changed the claim from
// suspended to launching. It is retained through that launch and takes the claim over as soon as
<<<<<<< ours
// the agent is ready, rather than being refused in launching and losing the operator's hold.
func TestAnOperatorSuspendRacingARuleResumeIsHeldAcrossTheLaunch(t *testing.T) {
	t.Parallel()
||||||| base
// the agent is ready, rather than being refused in launching and losing the operator's hold.
func TestAnOperatorSuspendRacingARuleResumeIsHeldAcrossTheLaunch(t *testing.T) {
=======
// the agent is ready, rather than being refused in launching and lost.
func TestADaemonSuspendRacingARuleResumeIsHeldAcrossTheLaunch(t *testing.T) {
>>>>>>> theirs
	h := newHarness(t)
	suspendedBy(h, SuspendedByDaemon)
	h.must(RequestRuleResume{Claim: testToken, Reason: "it owns its issue's phase"})
	h.wantState(StateLaunching)

	if err := h.handle(RequestSuspend{Claim: testToken, Reason: "the tree lingers", By: SuspendedByDaemon}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("daemon suspend during launch = %v, want ErrSuspendHeld", err)
	}
	if claim := h.claim(); !claim.SuspensionHeld || claim.SuspensionHeldBy != SuspendedByDaemon {
		t.Fatalf("the launching claim reports %+v, want the daemon's suspension held", claim)
	}
	h.connect()
	h.register()
	h.must(RequestReady{Claim: testToken, Generation: h.generation(), Session: session})
	h.wantState(StateSuspended)
	if claim := h.claim(); claim.SuspendedBy != SuspendedByDaemon {
		t.Fatalf("the claim records %q, want the daemon", claim.SuspendedBy)
	}
	h.wantCalls("Resume", 1)
	h.wantCalls("Suspend", 2)
}

// A suspension that may not be held (RequestSuspend.NeverHold) is refused by a launch that has
// not registered too, and retains nothing: a caller that read the claim idle can find it
// relaunching by the time its request reaches the lock, and it reports a refusal to its own
// caller as nothing having happened (api's suspendForFreshSession). The launch runs on and the
// agent comes up ready, as it would had the request never been made.
func TestASuspensionThatIsNeverHeldIsRefusedByALaunchThatIsNotReady(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	suspendedBy(h, SuspendedByDaemon)
	h.must(RequestRuleResume{Claim: testToken, Reason: "it owns its issue's phase"})
	h.wantState(StateLaunching)

	err := h.handle(RequestSuspend{Claim: testToken, Reason: "a fresh session was asked for",
		By: SuspendedByDaemon, NeverHold: true})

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
