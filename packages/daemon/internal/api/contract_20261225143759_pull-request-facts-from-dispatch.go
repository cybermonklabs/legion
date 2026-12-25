package api

// 20261225143759 pull-request-facts-from-dispatch: Dispatch serves an issue's pull requests, as
// `GET /api/v2/issues/{key}?include=pull_request,pull_request_heads` answers them, so
// `GET /legion/v1/state` and the issue record no longer carry an issue's `generation`, its
// `pullRequest`, its `pullRequests` or any task's `pullRequest` (`tasks.*.pullRequest`). A reader
// tells this shape from an earlier one by `generation`, which every issue of every earlier daemon
// carries. A caller below this entry is served all four as before (withPullRequestFacts). The
// views of a check, a merge wait and a close wait keep the pull request they name.
//
// The observed view of the route, `GET /legion/v1/state?view=observed` (api.ObservedIssue), keeps
// `issues.<key>.generation` for every caller, which entry 20261221195623 put there for Dispatch's
// own Legion intake: that intake reads the view, states no contract, and
// legion_observations is the only place the generation reaches `include=blocker_evidence` of
// Dispatch's issue read. The outside reader this entry serves reads the whole state, which is
// where it tells the shapes apart; the observed view carries no `contract` block for it to read
// anyway. So `generation` is the one member the view carries that the whole state at this entry
// does not (observed_contract_test.go's observedMembers), as `admission.slots` is the one member
// the whole state carries that the view does not.
const pullRequestFactsFromDispatchContract = 20261225143759

// PullRequestFactsFromDispatchVersion is the contract from which the state and the issue record
// carry no issue's generation and no pull request of an issue or of its tasks.
func PullRequestFactsFromDispatchVersion() int {
	return entryNumber(pullRequestFactsFromDispatchContract)
}

func init() {
	registerEntry(contractEntry{
		id: pullRequestFactsFromDispatchContract, slug: "pull-request-facts-from-dispatch",
		standIns: []standIn{{contract: pullRequestFactsFromDispatchContract, issue: withPullRequestFacts}},
	})
}

func withPullRequestFacts(issue Issue) Issue {
	issue.pullRequestFactsShown = true
	return issue
}
