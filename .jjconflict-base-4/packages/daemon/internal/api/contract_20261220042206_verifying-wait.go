package api

// 20261220042206 verifying-wait: while the task that merges verifies, nothing re-attests or
// returns an input, and a task that move would rejoin or return (a passed task, or a running one
// that waited for its attestation) waits for that verifying. The state answers such a task's
// `wait` as `verifying` and its `waitsFor.task` as the task that merges, with no `waitsFor.agent`;
// a completion of it is refused `409 ATTESTATION_WAITING` as before, its words naming the
// verifying and the task that merges. Once the verifying ends, the next settle gives the task its
// wait back and rejoins or returns it where it still would. No request or answer shape changes,
// and no value table widens: `wait` is no enumerated field.
const verifyingWaitContract = 20261220042206

func init() {
	registerEntry(contractEntry{id: verifyingWaitContract, slug: "verifying-wait"})
}
