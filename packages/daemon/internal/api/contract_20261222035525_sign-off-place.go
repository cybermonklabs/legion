package api

// 20261222035525 sign-off-place: a task can name `acceptance:owner` before its implementation and
// more than once (`register_plan` and a project's `default_steps` take both), and each owner's
// sign-off completes the acceptance place its task stands at, not the task's first acceptance.
// `POST /legion/v1/signoff` takes `place`: the place of the acceptance step the architect signs
// off, from 1. The architect's grant spans every acceptance of its issue, so the workflow judges
// the place against the acceptance the task stands at when it judges the sign-off and again when it
// applies it, whether or not a run of that acceptance is open: a sign-off of another place is
// refused `409 SIGNOFF_STALE_ENTRY`, and one that names no place, where the task has more than one
// `acceptance:owner` step, `400 PLACE_REQUIRED`, naming those steps and the one the task stands at;
// each records nothing. An explicit place below 1 is refused `400 INVALID_PLACE`. A sign-off that
// names no place of a task with one acceptance is of that acceptance, as before. A plugin of an
// earlier contract sends no place, so it cannot sign off a task with more than one
// `acceptance:owner` step; only a plan or `default_steps` of this release holds such a task. The
// `legion` tool's `sign_off` sends the place it is given. No answer shape changes, and no value
// table widens.
const signOffPlaceContract = 20261222035525

func init() {
	registerEntry(contractEntry{id: signOffPlaceContract, slug: "sign-off-place"})
}
