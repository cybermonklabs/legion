package api

// 20261226084404 head-only-review-start: role-init can prepare the recorded head
// when the exact review base is absent. The daemon waits for a newer pod before
// binding a review that needs this capability, because older role-init requires
// both commit IDs. This entry changes no daemon API request or response fields.
const headOnlyReviewStartContract = 20261226084404

// DaemonAPIHeadOnlyReviewStart is the first contract that advertises a role-init
// that starts a review with a recorded head and no recorded base commit.
func DaemonAPIHeadOnlyReviewStart() int { return entryNumber(headOnlyReviewStartContract) }

func init() {
	registerEntry(contractEntry{id: headOnlyReviewStartContract, slug: "head-only-review-start"})
}
