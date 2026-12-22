package api

// The full and observed state views include `closeWaits: true` when the daemon's decision protects
// the issue's close. Other issues and callers below this entry omit the key. State change events
// carry `closeWaits` as true or null.
const closeWaitsContract = 20261222071537

func init() {
	registerEntry(contractEntry{
		id: closeWaitsContract, slug: "close-waits",
		bands: []stateNarrowing{{contract: closeWaitsContract, issue: withoutCloseWaits, dropped: "the issues' closeWaits"}},
	})
}

func withoutCloseWaits(issue Issue) (Issue, bool) {
	moved := issue.CloseWaits
	issue.CloseWaits = false
	return issue, moved
}
