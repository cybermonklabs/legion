package api

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

var stoppedSending = map[supervise.ClaimState]string{
	"suspended":        "claim-suspension-removed",
	"retired":          "claim-words",
	"launch_uncertain": "claim-words",
}

func TestTheDaemonSendsNoClaimStateAnEntryTookOutAndStillRecordsEach(t *testing.T) {
	t.Parallel()
	states := claimStates(t)
	if len(states) == 0 {
		t.Fatal("read no claim state from the supervise package: this proves nothing")
	}
	for gone, entry := range stoppedSending {
		if slices.Contains(states, gone) {
			t.Errorf("a claim can be %s, a state the %s entry says the daemon sends no more", gone, entry)
		}
		for _, recorded := range [][]EnumeratedValue{claimViewStates, agentActionStates} {
			if !slices.ContainsFunc(recorded, func(value EnumeratedValue) bool { return value.Value == string(gone) }) {
				t.Errorf("%s is no recorded value of %v, and a value a contract admitted stays admitted", gone, recorded)
			}
		}
	}
}

func TestClaimSuspensionRemovedContractServesTheStrandedStandInBelowItsEntry(t *testing.T) {
	t.Parallel()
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
