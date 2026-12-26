package api

// 20261225072159 review-routes-retained: R20 (dispatch://INFRA-3570/spec#b-w-in-flight)
// protects every supported upgrade and recovery path.
// Remove the routes and both tables, review_assignments and submitted_reviews, only when
// no supported sender still needs the routes, no open assignment or supported replay needs
// the records, and the supported rollback path preserves them.
const reviewRoutesRetainedContract = 20261225072159

func init() {
	registerEntry(contractEntry{id: reviewRoutesRetainedContract, slug: "review-routes-retained"})
}
