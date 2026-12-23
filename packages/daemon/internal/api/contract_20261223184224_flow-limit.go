package api

// 20261223184224 flow-limit: state reports each repository's configured target and flow limit.
// The ranked waiting line can identify a mid-phase member waiting to restart.
const flowLimitContract = 20261223184224

func init() {
	registerEntry(contractEntry{
		id: flowLimitContract, slug: "flow-limit",
		bands: []stateNarrowing{{contract: flowLimitContract, state: withoutFlowLimit, issue: withoutMemberRestartKind, dropped: "flow limits and the member restart kind"}},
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

func withoutMemberRestartKind(issue Issue) (Issue, bool) {
	if issue.WaitingLine == nil || issue.WaitingLine.Kind != "member_restart" {
		return issue, false
	}
	line := *issue.WaitingLine
	line.Kind = ""
	issue.WaitingLine = &line
	return issue, true
}
