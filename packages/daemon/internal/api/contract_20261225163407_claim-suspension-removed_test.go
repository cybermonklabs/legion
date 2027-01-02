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

func TestNoSupportedContractIsServedStrandedClaims(t *testing.T) {
	t.Parallel()
	contracts := SupportedContracts()
	if len(contracts) == 0 {
		t.Fatal("the registry supports no contract: this proves nothing")
	}
	if oldest := contracts[0]; oldest < shapedAnswersContract {
		t.Errorf("the oldest supported contract is %d, want %d or above: a plugin below %d parses strandedClaims as required, and no contract is served the key",
			oldest, shapedAnswersContract, shapedAnswersContract)
	}
	handler := stateServer(t, State{}, nil)
	for _, contract := range append([]int{ServingFloor - 1}, contracts...) {
		var served map[string]json.RawMessage
		if err := json.Unmarshal(stateStating(t, handler, "192.0.2.1:41000", contract), &served); err != nil {
			t.Fatal(err)
		}
		if stranded, carried := served["strandedClaims"]; carried {
			t.Errorf("contract %d was served strandedClaims %s, want no such key", contract, stranded)
		}
	}
}
