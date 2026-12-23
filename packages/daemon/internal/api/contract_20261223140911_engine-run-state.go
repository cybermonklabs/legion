package api

// engineRunStateContract shows the Dispatch run an issue's daemon work serves. Older
// readers still receive their historical generation and Dispatch mirrors on this route.
const engineRunStateContract = 20261223140911

func init() {
	registerEntry(contractEntry{
		id: engineRunStateContract, slug: "engine-run-state",
		standIns: []standIn{{contract: engineRunStateContract, issue: withLegacyIssueRunFacts}},
		bands: []stateNarrowing{{contract: engineRunStateContract, issue: withoutIssueRunEpoch, state: withoutAttemptRunFacts,
			dropped: "the issue's run epoch and attempt run facts"}},
	})
}

func withLegacyIssueRunFacts(issue Issue) Issue {
	issue.hideLegacyRunFacts = false
	return issue
}

func withoutIssueRunEpoch(issue Issue) (Issue, bool) {
	had := issue.RunEpoch != nil
	issue.RunEpoch = nil
	return issue, had
}

func withoutAttemptRunFacts(state State) (State, bool) {
	for i, attempt := range state.EngineAttempts {
		if attempt.RunEpoch == nil && attempt.Cause == "" {
			continue
		}
		attempts := append([]EngineAttemptView(nil), state.EngineAttempts...)
		for j := i; j < len(attempts); j++ {
			attempts[j].RunEpoch, attempts[j].Cause = nil, ""
		}
		state.EngineAttempts = attempts
		return state, true
	}
	return state, false
}
