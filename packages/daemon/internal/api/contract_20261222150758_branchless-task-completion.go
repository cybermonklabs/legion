package api

// 20261222150758 branchless-task-completion: POST /legion/v1/plans/register accepts tasks with
// no implementation or input work, including tasks with a reviewer step. A custom role of type
// implementation is sufficient without an implementer step.
// POST /legion/v1/handoff/complete takes the built-in reviewer's verdict when it reviews
// a task with no work or an explicitly nonmerging branch without a pull request.
// It requires pass or fail (400 REVIEWER_VERDICT_REQUIRED). A failed review that attests
// nothing returns to its named earlier step, or runs again itself as one return when it
// names no step and has no earlier implementation. Pull request reviews keep their normal gate.
// A task that explicitly opts out of merging completes implementation without a pull request,
// at its pushed branch head. An absent branch or a different head returns 409 HANDOFF_BRANCH_HEAD.
// An unreadable branch returns 502 HANDOFF_BRANCH_READ_FAILED.
// A built-in or plan-defined reviewer of a nonmerging branch reports pass or fail at the
// launch head, which must still equal the pushed branch head (409 ATTESTATION_OLD_HEAD).
// An unreadable branch returns 502 ATTESTATION_READ_FAILED. A pass attests that head.
// No request key, answer shape, or floor changes.
const branchlessTaskCompletionContract = 20261222150758

func init() {
	registerEntry(contractEntry{id: branchlessTaskCompletionContract, slug: "branchless-task-completion"})
}
