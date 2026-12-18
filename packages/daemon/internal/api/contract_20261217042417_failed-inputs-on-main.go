package api

// 20261217042417 failed-inputs-on-main: in a run with task attestations, a testing or review
// completion every one of whose failed tasks is merged as that task's own work (its own pull request
// merged into the issue's base), an implementing task failed by its own tester or reviewer included,
// is refused `409 FAILED_INPUTS_ON_MAIN`, unspent, and changes nothing: no return can take merged
// work back, so the failure is main's. The refusal's words name the task and the failed tasks, and
// tell the worker to pass its step instead, a reviewer after it approves the pull request. A failure
// that also names unmerged tasks returns those alone, each to its last implementation step,
// verifying and done ones included. A pull request review that requests changes of only such tasks
// is not applied, and its reviewer is told so once. A task that implements nothing fails its inputs,
// never itself, whichever pull request the review rejected. The workflow core decides each of these
// (INFRA-3570). No request or answer shape changes, and no value table widens.
const failedInputsOnMainContract = 20261217042417

func init() {
	registerEntry(contractEntry{id: failedInputsOnMainContract, slug: "failed-inputs-on-main"})
}
