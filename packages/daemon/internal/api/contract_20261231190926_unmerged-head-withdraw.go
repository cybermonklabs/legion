package api

// 20261231190926 unmerged-head-withdraw: `POST /legion/v1/defects/withdraw` withdraws an
// `unmerged_head` reason, which it refused `409 DEFECT_HEAD_NOT_MERGED` before this entry whatever
// its pull requests, when Dispatch shows each pull request of the reason's commit closed without a
// merge under each of its names, and shows the commit of each other open or merged pull request of
// the issue. A pull request of the commit is one whose head is the commit, one an attempt of the
// reason's task reported with the commit, or one a run of that task in the reason's generation named
// while it started or ended at the commit. The withdrawal keeps the reason on record with the
// architect's words and answers `200` with `state` `withdrawn`, as for any defect. It still refuses
// `409 DEFECT_HEAD_NOT_MERGED`, and its message names what it found, while such a pull request is
// open or merged under any of its names, when no record names one, when Dispatch shows no state for
// one, and while another open or merged pull request of the issue may hold the commit. It refuses
// `409 DEFECT_IN_MERGED_CHANGE` a reason whose commit a merge was proved to hold,
// `502 DISPATCH_READ_FAILED` when it cannot read the issue's workflow or pull requests in Dispatch,
// and `500 DISPATCH_UNAVAILABLE` where the daemon has no Dispatch client; each refusal changes
// nothing. It reads the defect and Dispatch only for the architect that owns the issue, so another
// architect is refused `403 DEFECT_WITHDRAW_NOT_OWNER` whatever Dispatch answers. A `defect` that is
// no positive number is now checked as any other: an architect that does not own the issue is
// refused `403 DEFECT_WITHDRAW_NOT_OWNER`, where before this entry every architect was refused
// `404 DEFECT_NOT_FOUND`. For the owning architect, `404 DEFECT_NOT_FOUND`
// names the ID and kind of each open defect of the issue, with the task and commit of a live
// `unmerged_head` reason. No route, request field or answer key moves, and each refusal has the
// shape every refusal has; TestWithdrawDefectAnswersEachCase and
// TestASessionsDoneOfAVerifyingIssueStandsOnceItsUnmergedHeadReasonIsWithdrawn hold it. Why: a
// live reason sets back a session's done of a verifying issue, and a commit whose pull request was
// closed on purpose never merges, so before this entry such an issue could not leave verifying.
const unmergedHeadWithdrawContract = 20261231190926

func init() {
	registerEntry(contractEntry{id: unmergedHeadWithdrawContract, slug: "unmerged-head-withdraw"})
}
