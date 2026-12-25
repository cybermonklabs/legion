package supervise

import "testing"

func TestAPodlessPauseStopDoesNotBindATaskRoundToTheSharedPod(t *testing.T) {
	t.Parallel()
	c := wakeClaim(testToken, StateSuspended)
	c.SuspendedBy = SuspendedByReleased
	c.UpdateRound, c.UpdateSandbox = PodRound("pod-task"), "legion-test-pod-task"
	h, flag, stops := pauseHarness(t, c, pacedDeps(wakeRate))
	h.rt.ScriptIssuePod(c.Issue, "pod-shared")
	flag.set(7)

	h.must(RequestRuleResume{Claim: h.token, Reason: "a listener wake"})
	h.advance(0)
	calls := stops.wantStops(t, stopCall{stop: PauseStop{Pause: 7, LaunchOwed: true}, landed: true})
	if got := calls[0].stop.PodUID; got != "pod-task" {
		t.Errorf("the pause stop covers pod %q, want the task round's pod-task", got)
	}
}
