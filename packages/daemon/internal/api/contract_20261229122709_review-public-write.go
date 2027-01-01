package api

// 20261229122709 review-public-write: review submission checks the final body and each inline
// comment with the existing public-write guards before creating a GitHub review, including an
// elapsed retry. Refused text returns 422 REVIEW_TEXT_REFUSED; an unavailable configured check
// or unavailable Legion private-name rules return 503 REVIEW_TEXT_CHECK_FAILED. An unconfigured
// shared check is skipped, as it is for legion gh. Both failures name the field and make no
// GitHub write. Completed replay and recovery keep their answers without checking text because
// neither creates a review.
// Why: daemon-submitted reviews must pass the same checks as reviews sent through legion gh.
const reviewPublicWriteContract = 20261229122709

func init() {
	registerEntry(contractEntry{id: reviewPublicWriteContract, slug: "review-public-write"})
}
