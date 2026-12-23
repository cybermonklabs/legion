package api

// 20261223001920 linked-review-assignment: POST /legion/v1/reviews/assign no longer returns
// 409 PULL_REQUEST_RECORDED or OWN_PULL_REQUEST_OPEN. An issue can track work carried by another
// pull request without preventing its review. The built-in reviewer launches at the active
// assignment even while its task's own pull request is open. A named submission uses the
// matching assignment's head instead of an own or linked record's head. An unnamed submission
// still targets the task's own pull request. When the built-in reviewer submits at the assigned
// head, the daemon records the review and clears that assignment in the same transaction.
// To replace an unfinished side review, the architect can assign the issue's own pull request.
// The request and answer shapes do not change.
const linkedReviewAssignmentContract = 20261223001920

func init() {
	registerEntry(contractEntry{id: linkedReviewAssignmentContract, slug: "linked-review-assignment"})
}
