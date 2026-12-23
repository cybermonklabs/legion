package api

// 20261223090528 engine-attempt-state: the project state names A2 session attempts
// from each issue's current run with the request and session identifiers when set.
const engineAttemptStateContract = 20261223090528

func init() {
	registerEntry(contractEntry{
		id: engineAttemptStateContract, slug: "engine-attempt-state",
		bands: []stateNarrowing{{contract: engineAttemptStateContract, state: withoutEngineAttempts,
			dropped: "the A2 session attempts"}},
	})
}

func withoutEngineAttempts(state State) (State, bool) {
	had := len(state.EngineAttempts) != 0
	state.EngineAttempts = nil
	return state, had
}
