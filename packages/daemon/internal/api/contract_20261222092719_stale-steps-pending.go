package api

// 20261222092719 stale-steps-pending: handoff/complete refuses a merger's
// report while a step owes a fresh pass (409 STALE_STEPS_PENDING) or Legion
// has not read the reported head (409 HANDOFF_MERGE_HEAD_UNREAD). A task
// without its own merge can complete a stale-step rerun while it stays passed.
// A rerun that only reads cleanup cannot pass after pushing a commit
// (409 RERUN_CLEANUP_PUSH). The signoff request's optional head is required
// when acceptance runs again at its merge (409 SIGNOFF_HEAD_REQUIRED).
// Both review and acceptance reruns can report the earlier head across forward
// merges of the default branch. While Legion reads the comparison, review
// returns 409 REVIEW_HEAD_CHECK_PENDING and signoff returns 409
// SIGNOFF_HEAD_CHECK_PENDING without recording the report or acceptance.
// A request to merge main forward does not settle this comparison, even after
// it lands. A tester can receive HANDOFF_HEAD_MERGED_FORWARD while Legion
// checks the carry. When the comparison of a pending rerun report answers,
// Legion asks its worker to retry if the read head carries, or starts the
// stale steps at the new head if the comparison finds new work.
const staleStepsPendingContract = 20261222092719

func init() {
	registerEntry(contractEntry{id: staleStepsPendingContract, slug: "stale-steps-pending"})
}
