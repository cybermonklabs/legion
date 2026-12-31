package api

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry:  capacityHoldContract,
		states: func(*testing.T) []State { return []State{stateWithCapacityHold()} },
	})
}

func stateWithCapacityHold() State {
	first := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	return State{CapacityHold: &CapacityHoldView{Until: first.Add(2*time.Minute + 20*time.Second), HeldWakes: 4, HeldAdmissions: 2,
		Cause: []CapacityRefusalView{
			{Claim: "legion-1-implementer", Status: 429, At: first},
			{Claim: "legion-1-implementer", Status: 529, At: first.Add(10 * time.Second)},
			{Claim: "legion-2-tester", Status: 429, At: first.Add(20 * time.Second)},
		},
	}}
}

func TestTheStateGivesTheHoldItsCauseAndItsCounts(t *testing.T) {
	t.Parallel()
	state := stateWithCapacityHold()
	read := func(state State, contract int) *CapacityHoldView {
		t.Helper()
		body, _ := stateNarrowedStating(t, state, "10.1.24.9:4100", podClaims(DaemonAPIVersion()), contract)
		var answer struct {
			Hold *CapacityHoldView `json:"capacityHold"`
		}
		if err := json.Unmarshal(body, &answer); err != nil {
			t.Fatalf("decode state response: %v", err)
		}
		return answer.Hold
	}
	if got := read(state, DaemonAPIVersion()); !reflect.DeepEqual(got, state.CapacityHold) {
		t.Fatalf("state served hold %+v, want %+v", got, state.CapacityHold)
	}
	if got := read(state, entryNumber(capacityHoldContract)-1); got != nil {
		t.Fatalf("older state caller received %+v", got)
	}
	if got := read(State{}, DaemonAPIVersion()); got != nil {
		t.Fatalf("state without a hold returned %+v", got)
	}
}
