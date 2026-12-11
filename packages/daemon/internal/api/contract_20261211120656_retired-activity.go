package api

// 20261211120656 retired-activity: well-formed activity and secret-form turn-outcome reports
// naming a retired claim answer 409 CLAIM_RETIRED whatever secret the caller sends. Retirement clears the
// session secret, and a turn can end after the close. Older plugins treat this answer as a failed
// report, as they did the previous refusal, so DaemonAPIFloor does not move.
const retiredActivityContract = 20261211120656

func init() {
	registerEntry(contractEntry{id: retiredActivityContract, slug: "retired-activity"})
}
