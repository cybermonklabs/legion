package supervise

import (
	"errors"
	"testing"
)

// A daemon suspend (linger or an issue leaving the workflow) that reaches a rule-resuming launch
// waits through that launch and runs at ready. It is not silently finished while the claim keeps
// running.
func TestADaemonSuspendDuringARuleResumeLaunchIsHeldUntilReady(t *testing.T) {
	h := newHarness(t)
	suspendedBy(h, SuspendedByDaemon)
	h.must(RequestRuleResume{Claim: testToken, Reason: "it owns its issue's phase"})
	if err := h.handle(RequestSuspend{Claim: testToken, Reason: "the tree lingers", By: SuspendedByDaemon}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("daemon suspend during launch = %v, want ErrSuspendHeld", err)
	}
	if claim := h.claim(); !claim.SuspensionHeld || claim.SuspensionHeldBy != SuspendedByDaemon {
		t.Fatalf("the launch reports %+v, want the daemon suspension held", claim)
	}
	h.connect()
	h.register()
	h.must(RequestReady{Claim: testToken, Generation: h.generation(), Session: session})
	h.wantState(StateSuspended)
	if got := h.claim().SuspendedBy; got != SuspendedByDaemon {
		t.Fatalf("the claim records %q, want daemon", got)
	}
}

// The backlog's stop of a paused issue's claim (RequestSuspend.StopsALaunch) that reaches a launch
// whose agent has not come ready is not held for a ready: it stops the launched process and
// suspends the claim now, so the issue's slot can return though the agent never comes up.
//
// The negative control is the same suspension without the field, the daemon's other stops: it is
// held for the launch's ready, and stops nothing until then.
func TestABacklogStopOfALaunchThatIsNotReadyLandsAtOnce(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lands bool
	}{
		{name: "the backlog's stop", lands: true},
		{name: "a daemon stop held for the ready", lands: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			suspendedBy(h, SuspendedByDaemon)
			h.must(RequestRuleResume{Claim: testToken, Reason: "it owns its issue's phase"})
			h.wantState(StateLaunching)
			stops := len(h.calls("Suspend"))

			err := h.handle(RequestSuspend{Claim: testToken, Reason: "the issue is backlog", By: SuspendedByDaemon, StopsALaunch: tc.lands})

			if !tc.lands {
				if !errors.Is(err, ErrSuspendHeld) {
					t.Fatalf("the stop without StopsALaunch = %v, want ErrSuspendHeld", err)
				}
				h.wantState(StateLaunching)
				h.wantCalls("Suspend", stops)
				return
			}
			if err != nil {
				t.Fatalf("the backlog's stop of the launch = %v, want it suspended now", err)
			}
			h.wantState(StateSuspended)
			if claim := h.claim(); claim.SuspensionHeld || claim.SuspendedBy != SuspendedByDaemon || claim.Locator != nil {
				t.Fatalf("the claim is %+v, want it suspended by the daemon with no hold and no process", claim)
			}
			h.wantCalls("Suspend", stops+1)
		})
	}
}
