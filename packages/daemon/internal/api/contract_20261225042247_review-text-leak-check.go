package api

// 20261225042247 review-text-leak-check: POST /legion/v1/reviews/submit runs the shared leak
// check's text form over the review's body and inline findings before it records or posts the
// review. A finding (a credential, a customer's name or private code) is answered 422
// REVIEW_TEXT_REFUSED, and nothing is posted or recorded. A check that does not finish lets the
// review go out, logged and recorded as a miss, so a broken check never stops a review.
const reviewTextLeakCheckContract = 20261225042247

func init() {
	registerEntry(contractEntry{id: reviewTextLeakCheckContract, slug: "review-text-leak-check"})
}
