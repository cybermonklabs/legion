package actors

import "testing"

func TestSuspendWakeDecision(t *testing.T) {
	for _, tc := range []struct {
		name     string
		phase    string
		observed suspendObservation
		hold     bool
		want     suspendAction
	}{
		{"after role release before freeze", "suspend-release", actorRunning, false, abortSuspend},
		{"after freeze before call", "suspend-freeze", actorRunning, false, abortSuspend},
		{"call still in flight", "suspend-call", actorBusy, false, waitSuspend},
		{"lost reply after suspend committed", "suspend-call", actorSaved, false, recordSuspended},
		{"saved actor", "suspended", actorSaved, false, beginResume},
		{"saved actor under maintenance", "suspended", actorSaved, true, waitSuspend},
		{"resume reply lost after activation", "resume-call", actorRunning, false, finishResume},
		{"recorded call has no saved snapshot yet", "suspend-call", actorRunning, false, callSuspend},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := decideSuspendAction(tc.phase, true, tc.hold, tc.observed); got != tc.want {
				t.Fatalf("decision = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSuspendWithoutWakeKeepsSavedActor(t *testing.T) {
	if got := decideSuspendAction("suspended", false, false, actorSaved); got != waitSuspend {
		t.Fatalf("quiet suspended actor would take action %v", got)
	}
}
