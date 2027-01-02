package api

import (
	"slices"
	"strings"
)

// 20261220155657 claim-identities adds an issue's claims keyed by token, each with its
// role and claim view, and names the stopped claim in the controller's stop answer.
// Older callers receive neither new field.
// At every contract, an agent action with neither claim nor planTask returns 409 CLAIM_REQUIRED
// when multiple non-retired claims hold the role, listing their tokens. The operator's spawn
// refuses the same ambiguity with 409 and lists the tokens; without claim, planTask selects the
// task's agent.
//
// Correction: the entry fixture lists the values of each enumerated row sorted, as the fixture
// writer writes them from this entry's rows. It listed `cyber_policy`, `assigned_head_moved`,
// `awaiting_children`, `verifying` and `step` after the other values. Both composers of the
// fixtures sort a row's values, so the records are the same.
const claimIdentitiesContract = 20261220155657

func init() {
	registerEntry(contractEntry{
		id: claimIdentitiesContract, slug: "claim-identities",
		bands: []stateNarrowing{{contract: claimIdentitiesContract, issue: withoutIssueClaims,
			dropped: "the issues' claims"}},
		enumeratedFields: []EnumeratedField{
			{Answer: AnswerState, KeyPath: issueKeyPath + "claims.*.claim.state", Values: claimIdentityValues(claimViewStates)},
			{Answer: AnswerState, KeyPath: issueKeyPath + "claims.*.claim.updateState", Values: claimIdentityValues(updateStates)},
			{Answer: AnswerState, KeyPath: issueKeyPath + "claims.*.claim.failure.cause", Values: claimIdentityValues(failureCauses, cyberPolicyCause, assignedHeadMovedCause)},
			{Answer: AnswerState, KeyPath: issueKeyPath + "claims.*.claim.pendingCause", Values: claimIdentityValues(failureCauses, cyberPolicyCause, assignedHeadMovedCause)},
			{Answer: AnswerState, KeyPath: issueKeyPath + "claims.*.claim.pendingTask.phase", Values: claimIdentityValues(workflowPhases, awaitingChildren, verifyingPhase, valuesFrom(claimIdentitiesContract, "step"))},
		},
	})
}

func withoutIssueClaims(issue Issue) (Issue, bool) {
	moved := len(issue.Claims) != 0
	issue.Claims = nil
	return issue, moved
}

func claimIdentityValues(sets ...[]EnumeratedValue) []EnumeratedValue {
	var values []EnumeratedValue
	for _, set := range sets {
		for _, value := range set {
			values = append(values, EnumeratedValue{Value: value.Value, Since: claimIdentitiesContract})
		}
	}
	slices.SortFunc(values, func(a, b EnumeratedValue) int { return strings.Compare(a.Value, b.Value) })
	return values
}
