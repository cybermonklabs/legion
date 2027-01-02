package api

// 20270102054544 review-approval-direct: `POST /legion/v1/reviews/submit` refuses a new
// approval with `409 REVIEW_APPROVAL_DIRECT_REQUIRED`. When the daemon can prove the original
// assignment and reviewer, the refusal gives directions for a direct GitHub approval at the
// assigned pull request node and commit. The route recovers a direct approval only from authority
// recorded before the write. It reports `409 REVIEW_APPROVAL_UNCERTAIN` when that proof or a unique
// matching provider review is missing. It still posts comments and requests for changes.
// A completed receipt keeps its original identity. A replay leaves later assignments open.
// Assignment and submission request and response shapes, grants and reports are unchanged.
const reviewApprovalDirectContract = 20270102054544

func init() {
	registerEntry(contractEntry{id: reviewApprovalDirectContract, slug: "review-approval-direct"})
}
