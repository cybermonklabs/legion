package api

// 20270102015322 provider-capacity-hold: state names the active provider capacity
// hold, its deadline, the reports that qualify it, and the wakes and admissions it holds.
const providerCapacityHoldContract = 20270102015322

func init() {
	registerEntry(contractEntry{id: providerCapacityHoldContract, slug: "provider-capacity-hold",
		bands: []stateNarrowing{
			{contract: providerCapacityHoldContract, state: withoutProviderCapacityHold, dropped: "capacityHold"},
		},
	})
}

func withoutProviderCapacityHold(state State) (State, bool) {
	present := state.CapacityHold != nil
	state.CapacityHold = nil
	return state, present
}
