package api

// 20261226074928 operator-claim-compatibility: older operator clients decode claims strictly
// and state no contract, so only an explicit claim-words contract opts into the current shape.
const operatorClaimCompatibilityContract = 20261226074928

func init() {
	registerEntry(contractEntry{id: operatorClaimCompatibilityContract, slug: "operator-claim-compatibility"})
}
