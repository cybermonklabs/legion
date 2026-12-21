package api

// 20261218224358 commit-id-formats: report_defect's `head` (`POST /legion/v1/defects/report`, the
// defect-calls entry) and assign_review's `head` (`POST /legion/v1/reviews/assign`, the
// review-assignment entry) each take a full commit id of either object format Legion works: 40
// lower-case hex digits, a SHA-1 repository's, or 64, a SHA-256 repository's. Each refuses any
// other head as it refused one before, `400 DEFECT_HEAD_REQUIRED` and `400 INVALID_HEAD`, whose
// words now name a full commit id rather than a count of digits. submit_review (`POST
// /legion/v1/reviews/submit`, the review-submission entry) takes a pull request whose recorded head
// is a full commit id of either format, where one of 64 digits answered `409
// REVIEW_NO_PULL_REQUEST`. The daemon's own tables take either (migration
// `20261221012142_commit_id_formats`, which is no part of this number). Why: a SHA-256
// repository's heads are 64 digits, and a role or an architect working one could name none of
// them. A caller below this entry may still refuse a 64-digit head before it sends: the contracts'
// LegionReviewAssignRequest and LegionReviewSubmitRequest of a release below it hold `head` to 40
// digits. No request or answer shape changes, and no value table widens.
const commitIdFormatsContract = 20261218224358

func init() {
	registerEntry(contractEntry{id: commitIdFormatsContract, slug: "commit-id-formats"})
}
