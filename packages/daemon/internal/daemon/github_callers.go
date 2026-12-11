package daemon

import "github.com/sjawhar/envoy/githubrate"

// githubCallers is the caller vocabulary used by the rate counter.
var githubCallers = []string{
	callerPullRequestReads, callerMergeStateReads, callerOutbox, callerReviewBody,
	callerReviewPermission, callerDefaultBranch, callerRateReading,
	"handoff_pull_request", "token_identity", "leak_check", githubrate.Other,
}
