package api

// 20261223024530 agent-action-by-claim: the controller's six agent-action routes
// accept a body containing grantId and claim alone. The daemon authenticates the
// controller grant and reads the named claim's issue and role. An unknown claim,
// a claim of another project, or the controller's own claim is refused as NO_CLAIM.
// The existing issue-and-role request remains accepted for deployed callers.
// Neither the set of accepted JSON keys nor any response shape changes.
const agentActionByClaimContract = 20261223024530

func init() {
	registerEntry(contractEntry{id: agentActionByClaimContract, slug: "agent-action-by-claim"})
}
