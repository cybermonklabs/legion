package api

// 20261226173841 leak-check-cause-removed: no claim view carries `leakCheckCause` any more: not
// `api.ClaimView` in the state answer and the issue record, and not `api.OperatorClaim` in the
// operator's claim answers. Why: Legion runs no shared public leak check, so no launch is refused
// for want of one and no such cause is left to name. Every reader since contract 87 takes the key
// as optional, and every reader before it never read it, so a reader at any contract reads a body
// without it. No route and no other key moves, and the API floor does not change.
const leakCheckCauseRemovedContract = 20261226173841

func init() {
	registerEntry(contractEntry{id: leakCheckCauseRemovedContract, slug: "leak-check-cause-removed"})
}
