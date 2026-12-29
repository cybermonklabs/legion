package api

// 20261211120656 retired-activity: well-formed activity and turn-outcome reports
// naming a retired claim answer 409 CLAIM_RETIRED. Secret-form reports get that answer
// whatever secret they send; the boot-token form gets it when the claim is in memory
// and its token still resolves. Retirement clears the session secret, and a turn can
// end after the close. Older plugins treat this answer as a failed report, as they did
// the previous refusal, so DaemonAPIFloor does not move.
const retiredActivityContract = 20261211120656

func init() {
	registerEntry(contractEntry{id: retiredActivityContract, slug: "retired-activity"})
}
