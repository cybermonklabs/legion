package api

// 20261225164057 state-pull-request-fields-removed: the daemon reads no pull request, no merge
// state and no close wait from GitHub, and Dispatch verifies an issue's close, so `GET
// /legion/v1/state` and the issue record no longer carry an issue's `pullRequest`,
// `pullRequests`, `mergeWait`, `closeWait` or `submittedReviews`, nor a task's `pullRequest` or
// `mergeWait` (`issues.<key>.tasks.*`). A task's delivery and a reviewer's verdict are Dispatch's:
// its workflow snapshot names each pull request and whether it merged into a protected branch, and
// a reviewer's own report gives its verdict. The production check fields (`check`,
// `productionChecks`) are the daemon's own and stay. A caller below this entry is served the keys
// where an issue holds them (withPullRequestFields), as historical fixtures do; the daemon fills
// them for no issue, and every reader types them as optional.
const statePullRequestFieldsRemovedContract = 20261225164057

func init() {
	registerEntry(contractEntry{
		id: statePullRequestFieldsRemovedContract, slug: "state-pull-request-fields-removed",
		standIns: []standIn{{contract: statePullRequestFieldsRemovedContract, issue: withPullRequestFields}},
	})
}

func withPullRequestFields(issue Issue) Issue {
	issue.pullRequestsForCaller = true
	return issue
}
