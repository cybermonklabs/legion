package api

// 20261231033620 capacity-hold: GET /legion/v1/state includes the provider capacity hold
// while it stands. Its deadline, triggering refusals and counts describe which paced wakes
// and admissions remain held. An older caller gets the previous state shape.
// POST /legion/v1/claims/activity also accepts a claim's launch refusal count and up to
// eight numbered recent refusals, with their ages in milliseconds. A refusal-only report
// leaves session activity unchanged. An activity-only request keeps its existing authority.
const capacityHoldContract = 20261231033620

func init() {
	registerEntry(contractEntry{
		id: capacityHoldContract, slug: "capacity-hold",
		bands: []stateNarrowing{
			{contract: capacityHoldContract, state: withoutCapacityHold, dropped: "capacityHold"},
		},
	})
}

func withoutCapacityHold(state State) (State, bool) {
	present := state.CapacityHold != nil
	state.CapacityHold = nil
	return state, present
}
