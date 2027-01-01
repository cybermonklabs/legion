package api

// 20261229122709 review-public-write: review submission checks the final body and each inline
// comment with the shared public leak check, as legion gh does, before creating a GitHub review,
// including an elapsed retry. Refused text returns 422 REVIEW_TEXT_REFUSED; an unavailable
// configured check returns 503 REVIEW_TEXT_CHECK_FAILED. Where no check is configured and none
// is found, the route skips it, as legion gh does. Both failures name the field and make no
// GitHub write. Completed replay and recovery keep their answers without checking text because
// neither creates a review.
// Why: daemon-submitted reviews must pass the same checks as reviews sent through legion gh.
const reviewPublicWriteContract = 20261229122709

func init() {
	registerEntry(contractEntry{id: reviewPublicWriteContract, slug: "review-public-write"})
}
