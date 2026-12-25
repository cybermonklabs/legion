package api

// 20261225171543 handoff-pull-request-unavailable: `POST /legion/v1/handoff/complete`
// answers `503 HANDOFF_PULL_REQUEST_UNAVAILABLE` when it cannot read the open pull requests
// on the served implementation's branch and the issue's plan has several tasks. The handler
// records no handoff. The implementer can send the same report again when the read recovers.
// The daemon checks the reported commit against the pull request head for the served entry.
// When the task has moved past implementing, it compares the head of the recorded pull request
// without recording a GitHub update. It compares the live head for an open request and the
// recorded head for a merged request. Without a recorded pull request, one open candidate on
// the served branch supplies the head. Several candidates also return
// `503 HANDOFF_PULL_REQUEST_UNAVAILABLE`, with no handoff written. The implementer can send the
// same report again when only one candidate remains.
// A claim that serves no run receives the existing `409 HANDOFF_NO_RUN` before any handoff is
// recorded. The worker checks that the report still matches its local `@-` before sending it.
// A plan with one task or no plan keeps the earlier behavior of recording a handoff while the
// pull request is unread.
const handoffPullRequestUnavailableContract = 20261225171543

func init() {
	registerEntry(contractEntry{id: handoffPullRequestUnavailableContract, slug: "handoff-pull-request-unavailable"})
}
