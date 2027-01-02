package api

// 20270102065638 agent-proof-withdrawn: `POST /legion/v1/plans/register`, `POST /legion/v1/tasks/take` and
// `POST /legion/v1/roots/close` no longer read the header `DPoP` that 20270101225900 agent-proof added. A
// request with it is answered as one without it: it needs its `grantId`, or `400 MISSING_FIELD`. The daemon
// answers `USE_DPOP_NONCE`, `AGENT_PROOF_REFUSED`, `AGENT_KEY_UNKNOWN`, `AGENT_KEY_AMBIGUOUS` and
// `AGENT_NOT_REGISTERED` no more. Why: an architect that runs commands registers a plan, takes a task and
// closes an issue in Dispatch with its own login, and the daemon acts on what Dispatch records.
const agentProofWithdrawnContract = 20270102065638

func init() {
	registerEntry(contractEntry{id: agentProofWithdrawnContract, slug: "agent-proof-withdrawn"})
}
