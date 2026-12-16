package api

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// stoppedSending is the claim state the claim-suspension-removed entry takes out of what the
// daemon sends.
var stoppedSending = []supervise.ClaimState{"suspended"}

// The entry takes `suspended` out of what the daemon sends and adds none: no state a claim can be
// in (claimStates, read from the supervise package's source) is the word, so no claim view, issue
// record or agent action carries it; and the word stays a recorded value of the claim view's and
// the agent actions' state, because a value, once a contract admits it, stays admitted.
func TestTheDaemonSendsNoSuspendedClaimAndStillRecordsTheWord(t *testing.T) {
	states := claimStates(t)
	if len(states) == 0 {
		t.Fatal("read no claim state from the supervise package: this proves nothing")
	}
	for _, gone := range stoppedSending {
		if slices.Contains(states, gone) {
			t.Errorf("a claim can be %s, a state the claim-suspension-removed entry says the daemon sends no more", gone)
		}
		for _, recorded := range [][]EnumeratedValue{claimViewStates, agentActionStates} {
			if !slices.ContainsFunc(recorded, func(value EnumeratedValue) bool { return value.Value == string(gone) }) {
				t.Errorf("%s is no recorded value of %v, and a value a contract admitted stays admitted", gone, recorded)
			}
		}
	}
}

// A reader below the claim-suspension-removed entry requires `strandedClaims`, so it is served the
// key, always `[]`; a reader at the entry or above it is served no such key. The source's state
// holds no report at all, so what each caller reads is the stand-in and nothing of the state.
func TestClaimSuspensionRemovedContractServesTheStrandedStandInBelowItsEntry(t *testing.T) {
	entry := entryNumber(claimSuspensionRemovedContract)
	handler := stateServer(t, State{}, nil)
	for _, tc := range []struct {
		contract int
		want     string
	}{
		{contract: entry - 1, want: `[]`},
		{contract: entry},
		{contract: DaemonAPIVersion()},
	} {
		var served map[string]json.RawMessage
		if err := json.Unmarshal(stateStating(t, handler, "192.0.2.1:41000", tc.contract), &served); err != nil {
			t.Fatal(err)
		}
		if got := string(served["strandedClaims"]); got != tc.want {
			t.Errorf("contract %d was served strandedClaims %q, want %q", tc.contract, got, tc.want)
		}
	}
}
