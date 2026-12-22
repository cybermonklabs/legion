package api

// 20261222035525 sign-off-place: a task can name `acceptance:owner` before its implementation and
// more than once (`register_plan` and a project's `default_steps` take both), and each owner's
// sign-off completes the acceptance place its task stands at, not the task's first acceptance.
// `POST /legion/v1/signoff` takes `place`, optional: the place of the acceptance step the architect
// signs off, from 1. The architect's grant spans every acceptance of its issue, so a sign-off of
// an earlier acceptance sent again once the task stands at a later one names the earlier place,
// and the route refuses it `409 SIGNOFF_STALE_ENTRY`, recording nothing; a place below 1 is
// refused `400 INVALID_PLACE`. A request that names no place, as a plugin of an earlier contract
// sends, is of the acceptance its task stands at, as before. The `legion` tool's `sign_off`
// sends the place it is given. No answer shape changes, and no value table widens.
const signOffPlaceContract = 20261222035525

func init() {
	registerEntry(contractEntry{id: signOffPlaceContract, slug: "sign-off-place"})
}
