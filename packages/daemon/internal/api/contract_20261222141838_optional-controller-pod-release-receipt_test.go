package api

import (
	"encoding/json"
	"testing"
)

func stateWithPodUpdateWait(state State) State {
	state.PodUpdateWaits = []PodUpdateWaitView{{
		Issue: "LEGION-208", Pod: "pod-1", Round: "pod:pod-1",
		Reason: "The pod replacement waits for a role's machine.",
	}}
	return state
}

func init() {
	registerEntryTestRows(entryTestRows{
		entry: optionalControllerPodReleaseReceiptContract,
		states: func(*testing.T) []State {
			return []State{stateWithPodUpdateWait(State{})}
		},
		carry: stateWithPodUpdateWait,
	})
}

func TestPodUpdateWaitsAreReadableOnlyAtTheirContract(t *testing.T) {
	entry := entryNumber(optionalControllerPodReleaseReceiptContract)
	state := stateWithPodUpdateWait(State{})
	for _, contract := range []int{entry - 1, entry} {
		body, err := json.Marshal(stateFor(state, contract, contract, nil))
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(body, &fields); err != nil {
			t.Fatal(err)
		}
		if _, has := fields["podUpdateWaits"]; has != (contract == entry) {
			t.Errorf("contract %d: podUpdateWaits present = %t, want %t", contract, has, contract == entry)
		}
	}
}
