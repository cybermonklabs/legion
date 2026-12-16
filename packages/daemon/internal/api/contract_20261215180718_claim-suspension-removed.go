package api

// 20261215180718 claim-suspension-removed: no claim is suspended, and no stored state keeps an
// agent stopped (dispatch://INFRA-9097/comment/38bcdbc5-962c-4c40-90ae-91e1eb7ac639). The daemon's
// own end of a session lets the process go, keeps the recorded session and leaves the claim
// `queued`; what the issue's workflow, its backlog and the project's pause want decides when the
// agent starts again. To stop an issue's work, a person or the controller moves the issue to
// backlog. Against the last released contract this entry changes four things.
//
// Five routes are removed, each answering `410 ROUTE_REMOVED` and changing nothing
// (removedSuspensionRoute): the controller's `POST /legion/v1/agents/suspend` and `/resume`, which
// pi-legion v25.5.0 calls, and the operator's `POST /legion/v1/operator/claims/{token}/suspend`,
// `/resume` and `/forget-session`, which the `legion` of legion-v28.13.1 calls. A fresh session
// leaves the recorded session behind itself, so no route forgets one on its own.
//
// `GET /legion/v1/state` loses `strandedClaims`, the claims nothing would wake: an ended claim is
// queued, and what wants it starts it. A caller below this entry, whose reader requires the key,
// is served `strandedClaims: []` (withStrandedClaimsStandIn), the one true value.
//
// The agent actions' answer (`POST /legion/v1/agents/stop` and `/retry`, AgentActionResponse)
// loses `suspendedBy`, `suspensionHeld` and `suspensionHeldBy`. Every reader of that answer takes
// the three as optional, so no caller is served them down (contract_shapes_test's
// optionalKeysNoLongerWritten); the operator claim answers lose the same three keys and
// `forgottenSession` and `forgottenSessionFile`, which no plugin parses, so nothing is served down
// there either.
//
// No answer serves `suspended` as a claim's `state`, `claim_stopped` as an issue's `why.state`, or
// any suspension source. The entry takes `suspended` out of the claim view's `state` on the state
// route and the issue record and out of the agent actions' `state` (its retiredValues), so no
// reader from it up names the word; the readers below it still admit it and the other words, so
// their domains stay as recorded.
//
// The fresh session (`POST /legion/v1/claims/fresh-session`, `legion claims retry
// --fresh-session`) is one decision of the claim's machine: it lets the process or the launch go,
// leaves the session behind and launches a new agent, and it reaches a queued claim too; a failed
// or retired claim takes the retry in a new session. Its answer's shape is unchanged.
const claimSuspensionRemovedContract = 20261215180718

func init() {
	registerEntry(contractEntry{
		id: claimSuspensionRemovedContract, slug: "claim-suspension-removed",
		standIns: []standIn{{contract: claimSuspensionRemovedContract, state: withStrandedClaimsStandIn}},
		removedRoutes: map[string]int{
			"POST /legion/v1/agents/suspend":                         claimSuspensionRemovedContract,
			"POST /legion/v1/agents/resume":                          claimSuspensionRemovedContract,
			"POST /legion/v1/operator/claims/{token}/suspend":        claimSuspensionRemovedContract,
			"POST /legion/v1/operator/claims/{token}/resume":         claimSuspensionRemovedContract,
			"POST /legion/v1/operator/claims/{token}/forget-session": claimSuspensionRemovedContract,
		},
		retiredValues: []retiredValues{
			{answer: AnswerState, keyPath: "issues.*.architect.state", values: []string{"suspended"}},
			{answer: AnswerState, keyPath: "issues.*.workers.*.claim.state", values: []string{"suspended"}},
			{answer: AnswerAgentAction, keyPath: "state", values: []string{"suspended"}},
		},
	})
}

// withStrandedClaimsStandIn is the state carrying `strandedClaims: []`, the key this entry took
// off the route, for a reader below it that requires the key. Empty is the one true value: no
// claim is reported as one nothing will wake.
func withStrandedClaimsStandIn(state State) State {
	state.strandedClaimsShown = true
	return state
}
