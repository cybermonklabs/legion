package api

// 20261223001920 linked-review-assignment: POST /legion/v1/reviews/assign no longer returns
// 409 PULL_REQUEST_RECORDED or OWN_PULL_REQUEST_OPEN. An issue can track work carried by another
// pull request without preventing its review. The built-in reviewer launches at the active
// assignment before its task's own pull request, even if that pull request is open, and a named
// side submission uses the assigned head instead of a linked record's head. An unnamed submission
// still targets the task's own pull request. The request and answer shapes do not change.
const linkedReviewAssignmentContract = 20261223001920

func init() {
	registerEntry(contractEntry{id: linkedReviewAssignmentContract, slug: "linked-review-assignment"})
}
