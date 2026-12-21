package api

// 20261221123028 verification-branch-entry: register_plan refuses with 409 PLAN_REFUSED when a
// Verification check names a branch of a task that does not merge alone. register_gate refuses
// such a Verification version with 409 GATE_NON_MERGING_CHECK_BRANCH. Both name the check and
// task, and neither records the registration. A person's approval of such a version for a plan
// already in force tells the issue's architect once, in the notice kind
// `verification-branch-entry` (`record.validNoticeKinds`), which rides inside the payload of a
// notice row and is no key or value of an answer a plugin parses. No request or response fields
// change, so this entry holds no band, no value strip and no row.
const verificationBranchEntryContract = 20261221123028

func init() {
	registerEntry(contractEntry{id: verificationBranchEntryContract, slug: "verification-branch-entry"})
}
