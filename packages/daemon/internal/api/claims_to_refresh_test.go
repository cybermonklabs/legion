package api

import (
	"encoding/json"
	"testing"
)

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
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(drained, &wire); err != nil {
		t.Fatalf("decode the state %s: %v", drained, err)
	}
	if raw := string(wire[ClaimsToRefreshField]); raw != "0" {
		t.Fatalf("the drained state writes %s as %q, want the number 0", ClaimsToRefreshField, raw)
	}
}
