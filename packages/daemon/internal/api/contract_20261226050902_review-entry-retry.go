package api

// 20261226050902 review-entry-retry: a deciding review through `POST /legion/v1/reviews/submit`
// on a nonmerging task's own pull request during review requires the current reviewer claim,
// generation and entry. At the pull request's current head, a stale entry can read its original
// receipt when the claim, session, entry, issue, pull request, head and request fingerprint match
// a confirmed submission. A stale same-head request without that receipt returns
// `409 REVIEW_STALE_ENTRY` before submitting a review to GitHub. The request and answer shapes stay
// the same.
const reviewEntryRetryContract = 20261226050902

func init() {
	registerEntry(contractEntry{id: reviewEntryRetryContract, slug: "review-entry-retry"})
}
