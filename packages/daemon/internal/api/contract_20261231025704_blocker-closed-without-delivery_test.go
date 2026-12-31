package api

import (
	"slices"
	"testing"
)

func init() {
	carry := func(state State) State {
		state.Admission.Blocked = slices.Clone(state.Admission.Blocked)
		if len(state.Admission.Blocked) == 0 {
			state.Admission.Blocked = []BlockedIssue{{Issue: "LEGION-2", BlockedBy: []string{"LEGION-1"}}}
		}
		row := &state.Admission.Blocked[0]
		row.ClosedWithoutDelivery = slices.Clone(row.BlockedBy)
		return state
	}
	registerEntryTestRows(entryTestRows{
		entry: blockerClosedWithoutDeliveryContract,
		states: func(*testing.T) []State {
			return []State{carry(State{})}
		},
		carry: carry,
	})
}
