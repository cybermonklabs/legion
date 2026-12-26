package api

const headOnlyReviewStartContract = 20261226084404

// DaemonAPIHeadOnlyReviewStart is the first contract that advertises a role-init
// that starts a review with a recorded head and no recorded base commit.
func DaemonAPIHeadOnlyReviewStart() int { return entryNumber(headOnlyReviewStartContract) }

func init() {
	registerEntry(contractEntry{id: headOnlyReviewStartContract, slug: "head-only-review-start"})
}
