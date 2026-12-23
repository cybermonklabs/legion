package api

// 20261217042417 failed-inputs-on-main: in a run with task attestations, a testing or review
// completion that fails only tasks whose work counts as merged (including an implementing task
// failed by its own tester or reviewer) is refused `409 FAILED_INPUTS_ON_MAIN`. The refusal is
// unspent and changes nothing. It names the failed work without claiming a merge destination.
// The worker passes the step instead, a reviewer after it approves the pull request. A pull
// request review that requests changes of only such tasks is not applied, and its reviewer is told
// so once. A task that implements is failed by a review of its own pull request alone: a request
// for changes on a pull request the issue links is of other work, and sends it back to work that
// pull request. A task that implements nothing fails its inputs, never itself, whichever pull
// request the review rejected. A failure that also names unmerged tasks returns those alone. No
// request or answer shape changes, and no value table widens.
const failedInputsOnMainContract = 20261217042417

func init() {
	registerEntry(contractEntry{id: failedInputsOnMainContract, slug: "failed-inputs-on-main"})
}
