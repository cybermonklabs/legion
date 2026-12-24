package api

// engineRunStateContract adds an issue's runEpoch and an attempt's runEpoch and cause.
// State and issue records stop mirroring generation, ancestry, issue and task pull
// requests and merge waits, check, productionChecks, and the checks, children, pull
// requests, approvals and unread details in closeWait. Dispatch owns those facts.
// A caller below the entry still receives the legacy fields.
const engineRunStateContract = 20261223140911

func EngineRunStateVersion() int { return entryNumber(engineRunStateContract) }

func init() {
	registerEntry(contractEntry{
		id: engineRunStateContract, slug: "engine-run-state",
		standIns: []standIn{{contract: engineRunStateContract, issue: withLegacyIssueRunFacts}},
		bands: []stateNarrowing{{contract: engineRunStateContract, issue: withoutIssueRunEpoch, state: withoutAttemptRunFacts,
			dropped: "the issue's run epoch and attempt run facts"}},
	})
}

func withLegacyIssueRunFacts(issue Issue) Issue {
	issue.showLegacyRunFacts = true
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
