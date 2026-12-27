package api

// 20261226074928 operator-claim-compatibility: the operator claim routes serve the original
// stored state and omit inTurn unless Legion-Plugin-Contract states a valid positive contract
// at or above the claim-words entry (20261225163408). At and above it, single claims and every
// list member carry the current claim word and mandatory inTurn, including false. The current
// operator CLI states its own daemon API contract on every request to an operator route. Why:
// deployed operator clients read claims strictly and send no contract header, so an unstated
// caller must receive the shape it can read. This default applies only to operator claim replies;
// generic state reads, pod placement, agent-action defaults, authorization and spawn prompts do
// not change. The API floor does not change.
const operatorClaimCompatibilityContract = 20261226074928

func init() {
	registerEntry(contractEntry{id: operatorClaimCompatibilityContract, slug: "operator-claim-compatibility"})
}
