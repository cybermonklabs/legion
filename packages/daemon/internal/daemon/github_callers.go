package daemon

import "github.com/sjawhar/envoy/githubrate"

// githubCallers is the bounded metrics vocabulary; unlisted paths count as Other.
var githubCallers = []string{
	callerPullRequestReads, callerMergeStateReads, callerOutbox, "review_submit",
	callerReviewPermission, callerDefaultBranch, callerRateReading,
	"handoff_pull_request", "token_identity", "leak_check", githubrate.Other,
}
