package api

// 20261225171543 handoff-pull-request-unavailable: `POST /legion/v1/handoff/complete`
// answers `503 HANDOFF_PULL_REQUEST_UNAVAILABLE` when it cannot read the open pull requests
// on the served implementation's branch and the issue's plan has several tasks. The handler
// records no handoff. The implementer can send the same report again when the read recovers.
// The daemon checks this head because a projected task row cannot identify the entry the claim
// serves. A plan with one task or no plan keeps the earlier behavior of recording a handoff
// while the pull request is unread.
const handoffPullRequestUnavailableContract = 20261225171543

func init() {
	registerEntry(contractEntry{id: handoffPullRequestUnavailableContract, slug: "handoff-pull-request-unavailable"})
}
