package api

// 20261223001920 linked-review-assignment: POST /legion/v1/reviews/assign accepts a pull request
// an issue records or links and no longer returns 409 PULL_REQUEST_RECORDED. Adding or removing a
// link does not hide the assignment: an issue can track work carried by another issue's pull
// request without blocking its review. The reviewing issue's own open pull request still takes
// precedence. The request and answer shapes do not change.
const linkedReviewAssignmentContract = 20261223001920

func init() {
	registerEntry(contractEntry{id: linkedReviewAssignmentContract, slug: "linked-review-assignment"})
}
