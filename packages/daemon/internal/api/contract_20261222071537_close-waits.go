package api

// The full and observed state include closeWaits when the daemon protects the issue's close.
// They include closeWaitRequester when a named person's request has no pull request yet.
// Older callers omit both fields. State changes carry null when either field clears.
const closeWaitsContract = 20261222071537

func init() {
	registerEntry(contractEntry{
		id: closeWaitsContract, slug: "close-waits",
		bands: []stateNarrowing{{contract: closeWaitsContract, issue: withoutCloseWaits, dropped: "the issues' closeWaits and closeWaitRequester"}},
	})
}

func withoutCloseWaits(issue Issue) (Issue, bool) {
	moved := issue.CloseWaits || issue.CloseWaitRequester != ""
	issue.CloseWaits, issue.CloseWaitRequester = false, ""
	return issue, moved
}
