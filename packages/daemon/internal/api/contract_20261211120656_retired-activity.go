package api

// 20261211120656 retired-activity: an activity report for a retired claim answers 409
// CLAIM_RETIRED. Retirement clears the session secret, and a turn can end after the close.
const retiredActivityContract = 20261211120656

func init() {
	registerEntry(contractEntry{id: retiredActivityContract, slug: "retired-activity"})
}
