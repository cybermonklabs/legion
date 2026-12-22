package api

// 20261221123028 verification-branch-entry: register_plan refuses with 409 PLAN_REFUSED when a
// Verification check names a branch of a task that does not merge alone, bare or qualified with
// the issue's repository, naming the check and task, and records nothing. register_gate takes such
// a Verification version. A person's approval of such a version for a plan in force, or a plan
// that comes into force under such an approved version, tells the issue's architect once, in the
// notice kind `verification-branch-entry` (`record.validNoticeKinds`), which rides inside the
// payload of a notice row and is no key or value of an answer a plugin parses. No request or
// response fields change, so this entry holds no band, no value strip and no row.
const verificationBranchEntryContract = 20261221123028

func init() {
	registerEntry(contractEntry{id: verificationBranchEntryContract, slug: "verification-branch-entry"})
}
