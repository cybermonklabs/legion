package api

// 20261225082003 merge-report-retired: `POST /legion/v1/handoff/complete` takes no
// `mergedPullRequest`. The daemon reads no pull request from GitHub, so it has nothing to verify a
// merger's report of a merge against: Dispatch records a pull request's delivery. A body that names
// `mergedPullRequest` is refused `MERGE_REPORT_RETIRED` (400) and records nothing, since the
// daemon would otherwise take the merger's report as a completion of another kind, and the
// refusals `MERGE_REPORT_FIELDS`, `MERGE_REPORT_NOT_CURRENT`, `MERGE_REPORT_INVALID`,
// `MERGE_REPORT_PULL_REQUEST`, `MERGE_REPORT_UNAVAILABLE` and `MERGE_REPORT_NOT_CONFIRMED` go.
const mergeReportRetiredContract = 20261225082003

func init() {
	const refusal = "a plugin below this entry reports the merge of the task's pull request for the daemon to verify on GitHub; " +
		"the daemon reads no pull request from GitHub now, so any value is refused (MERGE_REPORT_RETIRED)"
	var accepted []AcceptedField
	for _, field := range []string{"mergedPullRequest", "mergedPullRequest.repo", "mergedPullRequest.number", "mergedPullRequest.mergeCommit"} {
		accepted = append(accepted, AcceptedField{Route: "POST /legion/v1/handoff/complete", Field: field,
			LeftAt: mergeReportRetiredContract, Ignoring: refusal})
	}
	registerEntry(contractEntry{id: mergeReportRetiredContract, slug: "merge-report-retired", acceptedByName: accepted})
}
