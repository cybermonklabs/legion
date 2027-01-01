package supervise

import (
	"slices"
	"testing"
	"time"
)

// TestALaunchWhoseProcessNeverConnectsIsNeverStoredRunningAndEndsAsAFailedLaunch starts a claim whose
// processes spawn and never connect, and lets the registration deadline pass at each try up to the
// launch failure limit. Every state that the claim stores is one of a starting claim until the last,
// which is a gone claim whose cause is a launch that never registered: no stored state says the
// session runs, the waits before the tries grow, and the end is neither a stop nor a release.
func TestALaunchWhoseProcessNeverConnectsIsNeverStoredRunningAndEndsAsAFailedLaunch(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	limit := testLimits().LaunchFailures

	h.must(RequestSpawn{Claim: h.token})
	for range limit {
		h.advance(deadline)
	}

	var stored []ClaimState
	for _, c := range h.store.history() {
		if c.Token == h.token && (len(stored) == 0 || stored[len(stored)-1] != c.State) {
			stored = append(stored, c.State)
		}
	}
	for i, state := range stored {
		if last := i == len(stored)-1; !IsStarting(state) && !(last && IsGone(state)) {
			t.Fatalf("the claim stored the states %v, whose process never connected: %s says that the session runs", stored, state)
		}
	}
	if len(stored) == 0 || !IsGone(stored[len(stored)-1]) {
		t.Fatalf("the claim stored the states %v after %d registration deadlines, want them to end gone", stored, limit)
	}
	h.wantCalls("Spawn", limit)
	h.wantCalls("Release", 0)
	h.clock.mu.Lock()
	slept := slices.Clone(h.clock.slept)
	h.clock.mu.Unlock()
	if len(slept) != limit-1 {
		t.Fatalf("the machine waited %v before its tries, want a wait before each try after the first", slept)
	}
	for i, wait := range slept {
		if step := testLaunchBackoff << i; wait < step/2 || wait > step {
			t.Fatalf("the waits before the tries were %v: wait %d is not between %s and %s", slept, i+1, step/2, step)
		}
	}
	c := h.claim()
	if !c.Gone() || c.FailureCause != CauseNeverRegistered || c.Budgets.LaunchFailures != limit {
		t.Fatalf("the claim ended %s with the cause %q after %d launch failures, want gone with the cause %q after %d",
			c.State, c.FailureCause, c.Budgets.LaunchFailures, CauseNeverRegistered, limit)
	}
	if c.StopHolds() || c.State == StateQueued {
		t.Fatalf("the claim ended %s with the stop mark %d, want a failed launch, not a stop or a release", c.State, c.StoppedStartRow)
	}
	h.advance(time.Hour)
	h.wantCalls("Spawn", limit)
}
