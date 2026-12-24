package api

// 20261223080304 flow-runs: the full daemon state gains admission.flow, with the
// project’s recorded in-flight and recently delivered runs and their counts by repository.
// A caller below this entry is served no flow object.
const flowRunsContract = 20261223080304

func init() {
	registerEntry(contractEntry{
		id: flowRunsContract, slug: "flow-runs",
		bands: []stateNarrowing{
			{contract: flowRunsContract, state: withoutFlowRuns, dropped: "admission.flow"},
		},
	})
}

func withoutFlowRuns(state State) (State, bool) {
	moved := state.Admission.Flow != nil
	state.Admission.Flow = nil
	return state, moved
}
