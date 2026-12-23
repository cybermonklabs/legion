package api

import "testing"

func init() {
	registerEntryTestRows(entryTestRows{
		entry: engineAttemptStateContract,
		states: func(*testing.T) []State {
			return []State{stateWithEngineAttempt(State{})}
		},
		carry: stateWithEngineAttempt,
	})
}

func stateWithEngineAttempt(state State) State {
	state.EngineAttempts = []EngineAttemptView{{
		AttemptID: "00000000-0000-4000-8000-000000000012", RequestID: "00000000-0000-4000-8000-000000000013",
		Issue: "LEGION-208", Role: "implementer", SessionID: "session-implementer", State: "running",
	}}
	return state
}

func TestEngineAttemptsAreAbsentBelowTheirContract(t *testing.T) {
	state := stateWithEngineAttempt(State{})
	entry := entryNumber(engineAttemptStateContract)
	for _, contract := range []int{entry - 1, entry} {
		shaped := stateFor(state, contract, contract, nil)
		if visible := len(shaped.EngineAttempts) != 0; visible != (contract == entry) {
			t.Errorf("contract %d shows engine attempts %t, want %t", contract, visible, contract == entry)
		}
	}
}
