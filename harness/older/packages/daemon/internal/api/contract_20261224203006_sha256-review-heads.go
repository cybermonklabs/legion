package api

// 20261224203006 sha256-review-heads: `POST /legion/v1/reviews/assign` and `POST
// /legion/v1/reviews/submit` take the head of a pull request in a SHA-256 repository, a whole
// commit id of 64 lowercase hex digits as GitHub names it, beside a SHA-1 repository's 40
// (commitid.Valid); any other length and upper case are still `400 INVALID_HEAD` at assignment.
// The daemon records such a head in review_assignments and submitted_reviews (migration
// `20261224171038_review_heads_sha256`, which is no part of this number, widens both tables'
// checks), launches the reviewer at it, and its review reader (`legion review-read`, role-init's
// preparation) reads and verifies the commits in the repository's own object format, which the
// width of the head names. pi-shared's submit_review and pi-legion's assign_review send a 64-digit
// head from this entry on, and the plugin contracts' LegionReviewAssignRequest and
// LegionReviewSubmitRequest take it; a daemon below this entry answers an assignment of one 400
// INVALID_HEAD. No other route, request, key or value moves. A pod made below this entry runs a
// role-init that refuses a 64-digit review head, so a review launch at one into such a pod waits
// for the pod's update round (DaemonAPISHA256ReviewHeads). Why: Legion works issues of a SHA-256
// repository (theorem-labs/verified-software-internal), whose reviewers were refused at
// assignment and whose review reader could not read the commits.
const sha256ReviewHeadsContract = 20261224203006

// DaemonAPISHA256ReviewHeads is the first contract whose pods' role-init prepares a review of a
// 64-digit head: a review launch at such a head waits for a pod made at or above it.
func DaemonAPISHA256ReviewHeads() int { return entryNumber(sha256ReviewHeadsContract) }

func init() {
	registerEntry(contractEntry{id: sha256ReviewHeadsContract, slug: "sha256-review-heads"})
}
