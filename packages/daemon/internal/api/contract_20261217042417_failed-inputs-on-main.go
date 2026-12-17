package api

// 20261217042417 failed-inputs-on-main: in a run with task attestations, a testing or review
// completion of a task that implements nothing, every one of whose failed inputs is merged as that
// input's own work (its own pull request merged into the issue's base), is refused `409
// FAILED_INPUTS_ON_MAIN`, unspent, and changes nothing: no return can take merged work back, so the
// failure is main's. The refusal's words name the task and the inputs, and tell the worker to pass
// its step instead, a reviewer after it approves the pull request. A pull request review that
// requests changes of only such inputs is not applied, and its reviewer is told so once. A failure
// that also names unmerged inputs returns those alone. No request or answer shape changes, and no
// value table widens.
const failedInputsOnMainContract = 20261217042417

func init() {
	registerEntry(contractEntry{id: failedInputsOnMainContract, slug: "failed-inputs-on-main"})
}
