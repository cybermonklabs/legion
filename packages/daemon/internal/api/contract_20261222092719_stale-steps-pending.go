package api

// 20261222092719 stale-steps-pending: handoff/complete refuses a merger's
// report while a step owes a fresh pass (409 STALE_STEPS_PENDING) or Legion
// has not read the reported head (409 HANDOFF_MERGE_HEAD_UNREAD). A task
// without its own merge can complete a stale-step rerun while it stays passed.
// A rerun that only reads cleanup cannot pass after pushing a commit
// (409 RERUN_CLEANUP_PUSH). The signoff request's optional head is required
// when acceptance runs again at its merge (409 SIGNOFF_HEAD_REQUIRED), and
// it must match the head the task is merging (409 SIGNOFF_HEAD_MOVED).
const staleStepsPendingContract = 20261222092719

func init() {
	registerEntry(contractEntry{id: staleStepsPendingContract, slug: "stale-steps-pending"})
}
