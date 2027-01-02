package api

import (
	"testing"
	"time"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: providerCapacityHoldContract,
		states: func(t *testing.T) []State {
			return []State{stateHoldingProviderCapacity(populatedState(t))}
		},
		carry: stateHoldingProviderCapacity,
	})
}

func stateHoldingProviderCapacity(state State) State {
	at := state.Daemon.StartedAt
	state.CapacityHold = &CapacityHoldView{Until: at.Add(2 * time.Minute), HeldWakes: 4, HeldAdmissions: 3,
		Cause: []CapacityRefusalView{
			{Claim: "legion-examples-example-4-architect", Status: 429, At: at.Add(-30 * time.Second)},
			{Claim: "legion-examples-example-9-architect", Status: 529, At: at.Add(-15 * time.Second)},
			{Claim: "legion-examples-example-4-architect", Status: 429, At: at},
		}}
	return state
}
