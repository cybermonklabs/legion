package api

import (
	"encoding/json"
	"testing"
	"time"
)

func stateWithOperatorFaults(state State) State {
	state.OperatorFaults = []OperatorFaultView{{
		Kind: "workspace-no-reader", Issue: "LEGION-208", Dedupe: "workspace:208:42", NoticeRow: new(int64(42)),
		Evidence: json.RawMessage(`{"kind":"workspace-no-reader","reason":"No reader for the pod.","ref":"read:42"}`),
		OpenedAt: time.Unix(600, 0).UTC(),
	}}
	return state
}

func init() {
	registerEntryTestRows(entryTestRows{
		entry: operatorFaultsContract,
		states: func(*testing.T) []State {
			return []State{stateWithOperatorFaults(State{})}
		},
		carry: stateWithOperatorFaults,
	})
}

func TestOperatorFaultsAreAbsentBelowTheirContract(t *testing.T) {
	entry := entryNumber(operatorFaultsContract)
	state := stateWithOperatorFaults(State{})
	for _, contract := range []int{entry - 1, entry} {
		body, err := json.Marshal(stateFor(state, contract, contract, nil))
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(body, &fields); err != nil {
			t.Fatal(err)
		}
		if _, has := fields["operatorFaults"]; has != (contract == entry) {
			t.Errorf("contract %d has operatorFaults = %t, want %t", contract, has, contract == entry)
		}
	}
}
