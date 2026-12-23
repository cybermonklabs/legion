package api

import (
	"encoding/json"
	"testing"
)

// claimsToRefreshState is a state of a wave in flight: the lane has claims left to relaunch and
// a wake of its own already waiting for one of them. The count and the wakes are the pair a
// reader of a running wave needs, so the fixture of this band carries both.
func claimsToRefreshState() State {
	state := State{ClaimsToRefresh: 7, WakesWaiting: []WakeWaiting{}}
	return state
}

// The state route serves the count of claims the stale-plugin lane still has to relaunch onto
// this daemon's plugin, and serves it as a number on every body: a lane with nothing left is 0,
// never a missing key, since a reader that found the key absent would have been served the
// stripped body of a caller below the contract and could tell neither case from the other.
func TestTheCountOfClaimsLeftToRefreshIsServedAsANumber(t *testing.T) {
	t.Parallel()
	body := stateFrom(t, claimsToRefreshState(), "10.1.24.9:4100", podClaims(DaemonAPIVersion()))
	count, carried := claimsToRefreshServed(t, body)
	if !carried || count != 7 {
		t.Fatalf("the state %s is served %s = %d (carried %v), want the lane's 7", body, ClaimsToRefreshField, count, carried)
	}

	drained := stateFrom(t, State{}, "10.1.24.9:4100", podClaims(DaemonAPIVersion()))
	count, carried = claimsToRefreshServed(t, drained)
	if !carried || count != 0 {
		t.Fatalf("the drained state %s is served %s = %d (carried %v), want the key naming 0", drained, ClaimsToRefreshField, count, carried)
	}
	// Read on the wire rather than through the helper: 0 is the value, and `null` or an absent
	// key is what a strict reader of this contract refuses.
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(drained, &wire); err != nil {
		t.Fatalf("decode the state %s: %v", drained, err)
	}
	if raw := string(wire[ClaimsToRefreshField]); raw != "0" {
		t.Fatalf("the drained state writes %s as %q, want the number 0", ClaimsToRefreshField, raw)
	}
}
