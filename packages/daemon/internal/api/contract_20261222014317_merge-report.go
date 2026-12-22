package api

// 20261222014317 merge-report: Handoff completion can identify a pull request the merger saw
// GitHub merge. The request's commit is the pull request's head. mergedPullRequest names its
// repository, number and merge commit. A report changes nothing until GitHub confirms it.
const mergeReportContract = 20261222014317

func init() {
	registerEntry(contractEntry{id: mergeReportContract, slug: "merge-report"})
}
