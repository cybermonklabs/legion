package api

// 20261211144214 retired-owed-bridge: an owed read from the recorded session of a retired
// claim answers 200 with owes false, even after its machine leaves memory. A boot-token turn
// outcome of a retired claim answers 409 CLAIM_RETIRED while its current token resolves also
// after its machine leaves memory, where 20261211120656 answered it only for a claim in memory.
// A live claim with a wrong credential, an unknown claim and a claim of another project keep
// their earlier answers, except that an owed read of a claim with no machine now reads the store
// first and answers 500, where it answered 403, when that read fails; callers treat the two alike.
// Older plugins can read both answers, and an older Claude bridge logs the 409 as a refused
// report, so DaemonAPIFloor does not move.
const retiredOwedBridgeContract = 20261211144214

func init() {
	registerEntry(contractEntry{id: retiredOwedBridgeContract, slug: "retired-owed-bridge"})
}
