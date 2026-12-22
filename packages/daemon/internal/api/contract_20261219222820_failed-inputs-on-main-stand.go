package api

// 20261219222820 failed-inputs-on-main-stand: in a run with task attestations,
// `POST /legion/v1/handoff/complete` no longer answers `409 FAILED_INPUTS_ON_MAIN` (entry
// 20261217042417). A testing or review completion that fails a task whose work is already on main
// (its own pull request merged, and not into another issue's branch, or its passed head an
// ancestor of the head of the branch its own pull request targets), an implementing task failed
// by its own tester or reviewer included, is taken, spends its key, and its
// failure stands. No return can take merged work back, so for each failed task on main the issue
// records a defect of kind `defect` at the completing role and the head the completion names, whose
// text names that task and holds the completion's record and summary; the owning architect is told
// (`defect-reported`), and the issue's next change carries it. For a current completion whose
// failed tasks are all on main, the step goes on as after a pass. A current failure that also names
// tasks not on main returns those tasks as before. A first report of an ended run is attached to
// that run with its failure kept and defects recorded, without moving any step. A task whose own
// work is on main never returns. No request or answer shape changes, and no value table widens.
const failedInputsOnMainStandContract = 20261219222820

func init() {
	registerEntry(contractEntry{id: failedInputsOnMainStandContract, slug: "failed-inputs-on-main-stand"})
}
