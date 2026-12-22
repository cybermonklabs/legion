package api

// 20261221090631 reviewer-completion-verdict: POST /legion/v1/handoff/complete takes approve or
// changes from the recorded claim of a review step, with commit set to the reviewed head. The
// completion decides the round; a GitHub review does not. A review step with no valid word is
// refused 400 REVIEWER_VERDICT_REQUIRED, a verdict without commit 400 VERDICT_COMMIT_REQUIRED,
// and a verdict from another claim 403 VERDICT_CALLER_FORBIDDEN. A registered plugin below this
// entry may send pass for approve or fail for changes; either spelling uses the same receipt.
// The first verdict an entry takes stands. An identical retry answers HANDOFF_ALREADY_RECORDED.
// An opposite verdict answers 409 REVIEW_ALREADY_DECIDED if the round still stands after the
// first verdict. The daemon refuses it before writing to Dispatch if that verdict already stands
// when it judges the request. If both verdicts pass judgment before either applies, the second
// can leave a Dispatch handoff that no step references. The workflow does not advance twice.
// A different pull request, including one named only after delivery, answers 409
// REVIEW_PULL_REQUEST_MOVED. A stale head or an outstanding push on the reviewed pull request
// answers 409 REVIEW_HEAD_MOVED. If the head moves after judgment and before apply, the refusal
// can also leave an unreferenced Dispatch handoff. A built-in review report's head must match
// commit. Its decision must be approved for approve or changes_requested for changes. A missing
// or mismatched value answers 400 HANDOFF_REPORT_INVALID before any write.
// An older run without a kept type reads the configured step's type for the same verdict rules.
// A configured nonreview step sending approve or changes answers 400 VERDICT_ROLE_FORBIDDEN.
// POST /legion/v1/reviews/submit refuses approve in comment mode with 403 REVIEW_APPROVAL_FORBIDDEN
// without calling GitHub. REVIEW_EVENT_INVALID names approve and comment. The route still accepts
// request_changes, posts a COMMENT with its findings, and can recover a matching earlier
// CHANGES_REQUESTED review if its reply was lost. Neither decides a round.
// Tester and owner sign_off contracts and all body shapes are unchanged.
const reviewerCompletionVerdictContract = 20261221090631

func init() {
	registerEntry(contractEntry{id: reviewerCompletionVerdictContract, slug: "reviewer-completion-verdict"})
}
