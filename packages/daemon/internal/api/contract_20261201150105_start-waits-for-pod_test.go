package api

import (
	"encoding/json"
	"slices"
	"testing"
)

// The start-waits-for-pod entry (contract_20261201150105_start-waits-for-pod.go) adds no route, no
// request and no answer, so it registers no test rows: the key it adds to each issue is on the
// populated state golden itself (LEGION-220, whose start of checker waits for its pod; internal/
// daemon's populatedOutbox), and narrowingState, which is built on that golden, gives its band
// the key to take and its line to write.
//
// A caller at the entry's contract, and one stating none from no pod, which is served this
// daemon's own body, read LEGION-220's `startWaitsForPod` on both routes that serve an issue; a
// caller one contract below the entry reads it on neither, since a reader of an older contract
// parses the issue with a strict schema and refuses the whole body for a key it does not name.
// The control is the entry with no band: the caller below it is served the key.
func TestACallerBelowTheStartWaitsForPodEntryIsServedNoIssueWithTheKey(t *testing.T) {
	t.Parallel()
	state := populatedState(t)
	if waiting := state.Issues["LEGION-220"].StartWaitsForPod; !slices.Equal(waiting, []string{"checker"}) {
		t.Fatalf("the populated state's LEGION-220 names %v as waiting for its pod, want [checker]: this test proves nothing", waiting)
	}
	handler := stateServer(t, state, podClaims(0))
	entry := entryNumber(startWaitsForPodContract)
	for _, tc := range []struct {
		name     string
		remote   string
		contract int
		served   bool
	}{
		{name: "a caller in no pod stating no contract, served this daemon's own body", remote: "192.0.2.1:41000", served: true},
		{name: "the entry's contract", remote: statePodAddr + ":41000", contract: entry, served: true},
		{name: "the contract just below the entry", remote: statePodAddr + ":41000", contract: entry - 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inState, listed := issueViews(t, stateStating(t, handler, tc.remote, tc.contract))["LEGION-220"]
			if !listed {
				t.Fatalf("the state at contract %d serves no LEGION-220", tc.contract)
			}
			var inRecord map[string]any
			if err := json.Unmarshal(recordOf(t, handler, tc.remote, "LEGION-220", tc.contract), &inRecord); err != nil {
				t.Fatalf("decode the record of LEGION-220 at contract %d: %v", tc.contract, err)
			}
			for route, issue := range map[string]map[string]any{"state": inState, "record": inRecord} {
				waiting, carried := issue["startWaitsForPod"]
				if carried != tc.served {
					t.Errorf("the %s at contract %d carries LEGION-220's startWaitsForPod: %v, want %v", route, tc.contract, carried, tc.served)
				}
				if roles, _ := waiting.([]any); carried && !slices.Equal(roles, []any{"checker"}) {
					t.Errorf("the %s at contract %d serves LEGION-220's startWaitsForPod %v, want [checker]", route, tc.contract, waiting)
				}
			}
		})
	}
}
