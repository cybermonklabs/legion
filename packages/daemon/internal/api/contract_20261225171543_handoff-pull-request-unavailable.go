package api

// 20261225171543 handoff-pull-request-unavailable: `POST /legion/v1/handoff/complete`
// answers `503 HANDOFF_PULL_REQUEST_UNAVAILABLE` when it cannot read the open pull requests
// on the served implementation's branch and the issue's plan has several tasks. The handler
// records no handoff. The implementer can send the same report again when the read recovers.
// The daemon checks the reported commit against the pull request head for the served entry.
// For a late report, the daemon reads the pull request without recording a GitHub update.
// If the served run names a repository and pull request number, only that identity can
// supply the head, even if the pull request's row is missing. The daemon compares the live
// open head or the recorded merged head. If it cannot verify the named pull request after
// a successful read, it returns `409 HANDOFF_NO_PULL_REQUEST` before writing a handoff.
// Only a run without a saved identity may use the sole open pull request on its branch.
// Several candidates return `503 HANDOFF_PULL_REQUEST_UNAVAILABLE` without writing a handoff.
// The implementer can send the same report again when only one candidate remains.
// A claim that serves no run receives the existing `409 HANDOFF_NO_RUN` before any handoff is
// recorded. The worker checks that the report still matches its local `@-` before sending it.
// A plan with one task or no plan keeps the earlier behavior of recording a handoff while the
// pull request is unread.
const handoffPullRequestUnavailableContract = 20261225171543

func init() {
	registerEntry(contractEntry{id: handoffPullRequestUnavailableContract, slug: "handoff-pull-request-unavailable"})
}
