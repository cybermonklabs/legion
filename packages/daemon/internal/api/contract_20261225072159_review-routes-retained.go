package api

// 20261225072159 review-routes-retained: existing plugins can assign and submit reviews while
// their original reviewer attempts still run. Assigning a pull records the target for submission
// without starting or retrying a reviewer. Dispatch task reports use their own path.
// Count Pi Legion 34.0.5 (plugin contract 426) and earlier releases that expose either
// review tool as supported senders for these routes.
// R20 (dispatch://INFRA-3570/spec#b-w-in-flight) protects every supported upgrade and recovery path.
// Remove the routes and both tables, review_assignments and submitted_reviews, only when
// no supported sender still needs the routes, no open assignment or supported replay needs
// the records, and the supported rollback path preserves them.
const reviewRoutesRetainedContract = 20261225072159

func init() {
	registerEntry(contractEntry{id: reviewRoutesRetainedContract, slug: "review-routes-retained"})
}
