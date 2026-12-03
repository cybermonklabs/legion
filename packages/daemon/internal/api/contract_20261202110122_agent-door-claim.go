package api

// 20261202110122 agent-door-claim: Each of the six actions of the controller's agent door
// (`POST /legion/v1/claims/compact`, `fresh-session` and the four others, ClaimRequest) takes
// an optional `claim` beside `issue` and `role`. Two claims of one issue can hold one role:
// the agent of a key on a step of another role, and that role's own claim from an earlier plan.
// The `issue` and `role` reach the step's worker. A provider-errors notice names a claim by
// token (record.Notice.Claim), and `claim` lets the controller target it directly.
// The daemon refuses a token that is not an agent of `issue` in this project with
// 400 INVALID_CLAIM before it reads the grant. It returns 404 NO_CLAIM for a valid token it
// does not supervise, and 409 CLAIM_NOT_OF_ROLE if the claim holds another role than `role`.
// Omitting `claim` still reaches the step's worker. Older daemons refuse the member as unknown.
//
// For the step's worker, a compaction, fresh session or operator's spawn checks that the
// claim still works the step under the claim's lock (supervise.Standing). A fresh session's
// suspension that cancels a start in flight checks at the cancel, before taking the lock.
// If the step already moved, the daemon returns 409 without compacting the claim or replacing
// its session.
// A refused spawn (`POST /legion/v1/operator/claims`) launches nothing and sends no task.
// It retires a claim it just stored only if it is still queued without a launch.
// If a fresh session ran before the move but the phase restart is refused because the step
// moved, the daemon returns 200 with phaseNotRestarted.
const agentDoorClaimContract = 20261202110122

func init() {
	registerEntry(contractEntry{id: agentDoorClaimContract, slug: "agent-door-claim"})
}
