package supervise

import "testing"

func TestAnAttemptRunsOnlyFromItsFirstReadyHandshake(t *testing.T) {
	t.Parallel()
	for state, want := range map[ClaimState]string{
		StateQueued:          AttemptWanted,
		StateLaunching:       AttemptStarting,
		StateShimConnected:   AttemptStarting,
		StateRegistered:      AttemptStarting,
		StateLaunchUncertain: AttemptStarting,
		StateReady:           AttemptRunning,
		StateWorking:         AttemptRunning,
		StateIdle:            AttemptRunning,
		StateFailed:          AttemptFailed,
		StateRetired:         "",
	} {
		if got := AttemptState(state); got != want {
			t.Errorf("AttemptState(%s) = %q, want %q", state, got, want)
		}
	}
}

func TestAnAttemptIsTheClaimTokenAndLaunchGenerationOfARequestedSession(t *testing.T) {
	t.Parallel()
	requested := Claim{Token: "legion-a-b-req-x", Generation: 3, State: StateRegistered, Request: SessionRequest{ID: "0b9c6a1e-7c8f-4b2a-9d3e-1f2a3b4c5d6e"}}
	if got := requested.Attempt(); got != "legion-a-b-req-x:3" {
		t.Fatalf("the attempt is %q, want the claim token and launch generation", got)
	}
	for name, c := range map[string]Claim{
		"a claim no request names": {Token: "legion-a-b-implementer", Generation: 3, State: StateRegistered},
		"a queued request":         {Token: "legion-a-b-req-x", Generation: 0, State: StateQueued, Request: requested.Request},
	} {
		if got := c.Attempt(); got != "" {
			t.Errorf("%s has the attempt %q, want none", name, got)
		}
	}
}
