package supervise

import "testing"

// A suspended agent whose resume reaches its machine while the project is paused does not start:
// main's gate holds every launch of a claim that is not the controller's while the project is
// paused, whatever asked for it and whatever the claim's own holds (reserveWake's pauseHolds,
// checked before the exempt return). The launch runs nothing, and the next decision on the claim
// stops its agent for the pause with a launch owed, so the project's resume brings that agent back
// through the wake pacing. The routes refuse a fresh session's resume itself while paused (api's
// refusedWhilePaused); this is the machine under it, as a resume that reached it would be decided.
//
// The negative control is the gate's pause check undone (reserveWake's `pauseHolds` branch): the
// operator's resume starts the agent while the project is paused.
func TestAResumeWhileThePauseStandsDoesNotStart(t *testing.T) {
	t.Parallel()
	c := wakeClaim(testToken, StateSuspended)
	c.SuspendedBy = SuspendedByDaemon
	h, flag, stops := pauseHarness(t, c, pacedDeps(wakeRate))
	h.start(c)
	flag.set(7)

	h.must(RequestResume{Claim: h.token, By: AskedByOperator})

	h.wantStarts(h.token, 0)
	h.advance(0)
	h.wantStarts(h.token, 0)
	if got := h.claim(); got.State != StateSuspended || got.SuspendedBy != SuspendedByDaemon {
		t.Fatalf("the claim is %s by %q, want it suspended as released, its agent stopped again for the pause", got.State, got.SuspendedBy)
	}
	stops.wantStops(t, stopCall{stop: PauseStop{Pause: 7, LaunchOwed: true}, landed: true})
}
