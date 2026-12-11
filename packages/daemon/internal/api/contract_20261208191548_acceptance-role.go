package api

// Unkeyed acceptance, owner review and review without a PR end by explicit
// pass/fail at the commit read, not a GitHub review. Sign-off cannot complete a
// fresh agent's acceptance. Its role uses the existing older-client narrowing.
// A no-implementation task's reports name the commit they read.
const acceptanceRoleContract = 20261208191548

func init() {
	registerEntry(contractEntry{id: acceptanceRoleContract, slug: "acceptance-role"})
}
