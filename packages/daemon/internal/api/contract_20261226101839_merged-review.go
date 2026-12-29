package api

// 20261226101839 merged-review: `POST /legion/v1/reviews/submit` takes a review of the task's own
// pull request once that has merged, from whoever the route serves while it is open, and posts it at
// the merged head the record holds, where it answered `409 REVIEW_NO_PULL_REQUEST`. A supplied head
// must still be that head (`REVIEW_HEAD_MOVED`), and a review of merged work with no head is refused
// the same way where the reviewer's matching assignment names another. A pull request closed without
// merging and a linked pull request that is not open are refused as before. The reviewer's approval
// of the merged head ends the round. Its request for changes sends nothing back, since no return can
// take merged work back: the reviewer completes its step, and the daemon records a defect of the
// issue, which its next change carries. `POST /legion/v1/handoff/complete` takes that completion as
// a new one where the reviewer had already completed the round, where it answered `409
// HANDOFF_ALREADY_RECORDED` or `409 HANDOFF_RETRY_CHANGED`: a completion of a task whose own pull
// request merged and whose reviewer's row holds a request for changes is keyed by that review too,
// and a repeat of it after that review is dismissed is answered as already recorded. A review whose
// submission reached the daemon before the reviewer's entry was first raised decides nothing, whatever
// entry it names and whatever time GitHub gives it, where one still in flight across a return to reviewing
// decided the new round; one the daemon never posted counts from the retry that posts it. Why: a
// round whose pull request had merged could end by nothing its reviewer was able to do. No request
// or answer shape changes, and no value table widens.
const mergedReviewContract = 20261226101839

func init() {
	registerEntry(contractEntry{id: mergedReviewContract, slug: "merged-review"})
}
