package api

// 20261221090631 reviewer-completion-verdict: POST /legion/v1/handoff/complete takes approve or
// changes from the recorded claim of a review step, with commit set to the reviewed head. The
// completion decides the round; a GitHub review does not. A review step with no valid word is
// refused 400 REVIEWER_VERDICT_REQUIRED, a verdict without commit 400 VERDICT_COMMIT_REQUIRED,
// and a verdict from another claim 403 VERDICT_CALLER_FORBIDDEN. A registered plugin below this
// entry may send pass for approve or fail for changes; either spelling uses the same receipt.
// Tester, other custom step and owner sign_off contracts are unchanged. No body shape changes.
const reviewerCompletionVerdictContract = 20261221090631

func init() {
	registerEntry(contractEntry{id: reviewerCompletionVerdictContract, slug: "reviewer-completion-verdict"})
}
