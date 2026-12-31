package api

import "slices"

// 20261231025704 blocker-closed-without-delivery: admission.blocked names which of an issue's
// blockers are closed without delivery evidence. A caller below this entry receives blockedBy
// without closedWithoutDelivery.
const blockerClosedWithoutDeliveryContract = 20261231025704

func init() {
	registerEntry(contractEntry{
		id: blockerClosedWithoutDeliveryContract, slug: "blocker-closed-without-delivery",
		bands: []stateNarrowing{
			{contract: blockerClosedWithoutDeliveryContract, state: withoutClosedBlockerEvidence, dropped: "admission.blocked's closedWithoutDelivery"},
		},
	})
}

func withoutClosedBlockerEvidence(state State) (State, bool) {
	if !slices.ContainsFunc(state.Admission.Blocked, func(row BlockedIssue) bool { return len(row.ClosedWithoutDelivery) != 0 }) {
		return state, false
	}
	state.Admission.Blocked = slices.Clone(state.Admission.Blocked)
	for i := range state.Admission.Blocked {
		state.Admission.Blocked[i].ClosedWithoutDelivery = nil
	}
	return state, true
}
