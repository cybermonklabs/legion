package api

// 20261216175349 failed-inputs-on-main: a failed attestation is revoked on the implementation task
// it attested (INFRA-3570). A testing or review completion of a task that implements nothing that
// fails inputs now returns each failed input whose steps passed, verifying and done ones included,
// to its last implementation step, unless that input's own pull request merged, which puts its
// work on main. Such a failure every one of whose failed inputs is on main is refused
// `409 FAILED_INPUTS_ON_MAIN`, unspent, and changes nothing: no return can take that work back, so
// the failure is main's and the step passes. The refusal's words name the task and the inputs. No
// request or answer shape changes, and no value table widens.
const failedInputsOnMainContract = 20261216175349

func init() {
	registerEntry(contractEntry{id: failedInputsOnMainContract, slug: "failed-inputs-on-main"})
}
