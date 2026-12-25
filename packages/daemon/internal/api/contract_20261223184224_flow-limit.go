package api

// 20261223184224 flow-limit: the daemon can hold ordinary new runs when their repository reaches
// its flow limit. A person turns the holds off or on with `legion project flow-holds`, which posts
// the same-build operator route POST /legion/v1/operator/project/flow-holds with {holds, reason};
// no grant switches them, so no agent regulates admission. The route returns 403 without the
// operator bearer, changes the daemon's own project in the change's admission transaction and
// answers {holds}. It refuses a missing boolean or blank reason with 400 FLOW_HOLDS_INVALID, a
// daemon without a workflow with 409 FLOW_HOLDS_UNAVAILABLE, and an apply error with 500
// FLOW_HOLDS_FAILED.
// State adds admission.flow.holds and .entries, repository targetHours and limit (exact decimal
// strings, or null when unset), holding, and since (the first hold's time, or null). The entries
// record the reading at the decision, including its exact target and limit, and resume, true only
// on the start entry of the workflow's direct resume of a verification-parked issue, which no
// flow limit holds. The incremental state events carry those entries in state events of the kind
// `flow`, one `entries` array each, which a reader applies without replacing the admission block
// the events of the kind `admission` carry; an admission event carries the block alone, as it did
// before this entry. Every reader of the state stream takes the kind in the release that first
// carries this entry, the one the daemon that writes it ships in: Dispatch's state intake
// (packages/envoy/internal/dispatch/legion/state_message.go, which observes nothing for it), the
// TypeScript `legionStateMessage` union (packages/contracts/src/legion-api.ts) and the history
// store's state lane (events.legion_state_events), which keeps an event of any kind.
// The older-contract band keeps the flow runs and repository counts while omitting the new flow
// fields, so a caller that only knows the flow-runs entry receives the shape it already reads.
const flowLimitContract = 20261223184224

func init() {
	registerEntry(contractEntry{
		id: flowLimitContract, slug: "flow-limit",
		bands: []stateNarrowing{{contract: flowLimitContract, state: withoutFlowLimit, dropped: "flow limits and entries"}},
		enumeratedFields: []EnumeratedField{
			{Answer: AnswerState, KeyPath: "admission.flow.entries.*.kind", Values: valuesFrom(flowLimitContract, "start", "hold")},
		},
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
