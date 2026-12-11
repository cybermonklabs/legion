package api

// signoff and phase/backward accept optional commit, the full lower-case SHA
// the caller read. The engine records explicit-verdict review evidence and
// refuses replaced heads. After a landing, callers on this entry must name
// their commit. Older deployed callers retain their previous behavior.
// Both routes refuse malformed commit with 400 INVALID_COMMIT. A caller whose contract requires
// its reviewed head gets 409 OWNER_COMMIT_REQUIRED when it omits one after a landing or when no
// earlier step supplies it. A replaced head gets 409 HANDOFF_HEAD_MERGED_FORWARD.
// Both routes answer 409 OWNER_STEP_WAITS_FOR_MERGE_FORWARD only to the agent asked for the
// outstanding merge-forward work owed at its owner's step. An architect above may still sign off
// or request a backward move at the owner's acceptance. A backward move from another owner step
// by an architect other than its owner is BACKWARD_REFUSED, as is a move to a place the task
// cannot return to. Sign-off preflight refuses known wait and commit failures before any Dispatch
// acceptance or status write, and the fact revalidates them under its lock.
const reviewCommitContract = 20261208191539

func init() {
	registerEntry(contractEntry{id: reviewCommitContract, slug: "review-commit"})
}
