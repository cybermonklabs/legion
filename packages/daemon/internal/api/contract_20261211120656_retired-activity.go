package api

// 20261211120656 retired-activity: an authenticated turn-outcome retry returns
// its committed answer if the claim, generation and sequence still match.
// Other well-formed activity and turn-outcome reports for a retired claim answer
// 409 CLAIM_RETIRED when the caller proves the terminal launch. Retirement clears
// the active session secret. Older plugins treat the answer as a failed report,
// as they did the previous refusal, so DaemonAPIFloor stays the same.
const retiredActivityContract = 20261211120656

func init() {
	registerEntry(contractEntry{id: retiredActivityContract, slug: "retired-activity"})
}
