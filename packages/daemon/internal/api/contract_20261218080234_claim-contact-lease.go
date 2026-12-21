package api

// 20261218080234 claim-contact-lease: POST /legion/v1/claims/owed gains optional boolean lease.
// Omission and false remain nonrenewing reads. Only a current authenticated read with lease true
// renews the supervised claim's in-memory hour lease. The first ready starts that lease for a
// plugin at or above this entry, even if no marked read arrives; a repeated ready does not renew
// it. Older plugins have no lease. Confirmed shared API outages pause registration and lease
// accounting without a credit cap. This bounds a launch whose ready answer was lost without
// treating a reminder read, activity or unrelated request as evidence that boot returned.
// No answer or route is added, so the entry adds no serving-table row.
const claimContactLeaseContract = 20261218080234

// Build order, not this entry's timestamp, determines the deployed plugin's contract.
func ContactReportingContract() int { return entryNumber(claimContactLeaseContract) }

func init() {
	registerEntry(contractEntry{id: claimContactLeaseContract, slug: "claim-contact-lease"})
}
