package api

// 20261222150758 branchless-task-completion: POST /legion/v1/plans/register accepts tasks with
// no implementation or input work, including tasks with a reviewer step. A custom role of type
// implementation is sufficient without an implementer step.
// POST /legion/v1/handoff/complete takes the built-in reviewer's pass or fail verdict for a task
// with no work and no pull request. A failed test or review of a task with no work carries its
// report to the next step by default. The built-in reviewer must give a verdict
// on this path (400 REVIEWER_VERDICT_REQUIRED) and cannot name a return step (409 RETURN_REFUSED).
// Its pull request review still uses GitHub's decision.
// A task that explicitly opts out of merging completes implementation without a pull request,
// at its pushed branch head. An absent branch or a different head returns 409 HANDOFF_BRANCH_HEAD.
// An unreadable branch returns 502 HANDOFF_BRANCH_READ_FAILED.
// A built-in or plan-defined reviewer reports pass or fail at the launch head, which must
// still equal the task's pushed branch head. An unreadable branch returns 502
// ATTESTATION_READ_FAILED. A pass attests that head. A fail returns the work.
// No request key, answer shape, or floor changes.
const branchlessTaskCompletionContract = 20261222150758

func init() {
	registerEntry(contractEntry{id: branchlessTaskCompletionContract, slug: "branchless-task-completion"})
}
