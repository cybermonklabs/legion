package api

// 20261221104227 shared-return: handoff/complete takes a failed attestation of a task's joined
// input while that same input head is under rework. The failure shares the existing return and
// sends the report to its worker. Passes still require ready inputs, and no response shape changes.
const sharedReturnContract = 20261221104227

func init() {
	registerEntry(contractEntry{id: sharedReturnContract, slug: "shared-return"})
}
