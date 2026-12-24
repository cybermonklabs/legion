package api

// 20261223184224 flow-limit: the daemon can hold ordinary new runs when their repository reaches
// its flow limit. POST /legion/v1/project/flow-holds takes {grantId, holds, reason}. It refuses a
// missing grantId with 400 MISSING_FIELD, a redeemed grant without controller authority with 403
// CONTROLLER_REQUIRED, and an unusable grant with the usual grant refusal. The same-build operator
// route POST /legion/v1/operator/project/flow-holds takes {holds, reason} and returns 403 without
// the operator bearer.
// Both change the daemon's own project in the change's admission transaction and answer {holds}.
// They refuse a missing boolean or blank reason with 400 FLOW_HOLDS_INVALID, a daemon without a
// workflow with 409 FLOW_HOLDS_UNAVAILABLE, and an apply error with 500 FLOW_HOLDS_FAILED.
// State adds admission.flow.holds and .entries, repository targetHours and limit (exact decimal
// strings, or null when unset), holding, and since (the first hold's time, or null). The entries
// record the reading at the decision, including its exact target and limit, and resume, true only
// on the start entry of the workflow's direct resume of a verification-parked issue, which no
// flow limit holds. Incremental admission events carry those entries in flowEntries. The waiting
// line can identify a member_restart.
// The older-contract band keeps the flow runs and repository counts while omitting the new flow
// fields, so a caller that only knows the flow-runs entry receives the shape it already reads.
const flowLimitContract = 20261223184224

func init() {
	registerEntry(contractEntry{
		id: flowLimitContract, slug: "flow-limit",
		bands:           []stateNarrowing{{contract: flowLimitContract, state: withoutFlowLimit, dropped: "flow limits and entries"}},
		answers:         []Answer{{ID: AnswerFlowHolds, Routes: []string{"POST " + ProjectFlowHoldsRoute}, Since: flowLimitContract}},
		identityAnswers: []AnswerID{AnswerFlowHolds},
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

const AnswerFlowHolds AnswerID = "flow-holds"

func withoutFlowLimit(state State) (State, bool) {
	if state.Admission.Flow == nil {
		return state, false
	}
	flow := *state.Admission.Flow
	flow.beforeLimit = true
	state.Admission.Flow = &flow
	return state, true
}
