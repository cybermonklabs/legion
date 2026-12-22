package api

// 20261222150758 branchless-task-completion: POST /legion/v1/plans/register accepts tasks with
// no implementation or input work, including tasks with a reviewer step. A custom role of type
// implementation is sufficient without an implementer step.
// POST /legion/v1/handoff/complete takes the built-in reviewer's pass or fail verdict for a task
// with no work and no pull request. Either verdict advances the task without returning work.
// It refuses a missing verdict with 400 REVIEWER_VERDICT_REQUIRED. A pull request review still
// does not accept the reviewer's verdict in place of GitHub's decision.
// A task that explicitly opts out of merging can complete implementation at its pushed commit
// without a pull request. A built-in reviewer of its work reports pass or fail at the launch head,
// which must still equal the task's pushed branch head. A pass attests that head. A fail returns
// the work as an ordinary failed attestation. No request key, answer shape, or floor changes.
const branchlessTaskCompletionContract = 20261222150758

func init() {
	registerEntry(contractEntry{id: branchlessTaskCompletionContract, slug: "branchless-task-completion"})
}
