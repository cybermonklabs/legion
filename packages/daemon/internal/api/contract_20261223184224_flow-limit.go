package api

// 20261223184224 flow-limit: state reports each repository's configured target and flow limit.
// The ranked waiting line can identify a mid-phase member waiting to restart.
const flowLimitContract = 20261223184224

func init() {
	registerEntry(contractEntry{
		id: flowLimitContract, slug: "flow-limit",
		bands: []stateNarrowing{{contract: flowLimitContract, state: withoutFlowLimit, dropped: "flow limits and entries"}},
		enumeratedFields: []EnumeratedField{
			{Answer: AnswerState, KeyPath: "admission.flow.entries.*.kind", Values: valuesFrom(flowLimitContract, "start", "hold")},
			{Answer: AnswerState, KeyPath: "admission.flowEntries.*.kind", Values: valuesFrom(flowLimitContract, "start", "hold")},
		},
		enumeratedValues: []enumeratedValues{{
			answer: AnswerState, keyPath: issueKeyPath + "waitingLine.kind",
			values: valuesFrom(flowLimitContract, "member_restart"),
		}},
	})
}

func withoutFlowLimit(state State) (State, bool) {
	if state.Admission.Flow == nil {
		return state, false
	}
	flow := *state.Admission.Flow
	flow.beforeLimit = true
	state.Admission.Flow = &flow
	return state, true
}
