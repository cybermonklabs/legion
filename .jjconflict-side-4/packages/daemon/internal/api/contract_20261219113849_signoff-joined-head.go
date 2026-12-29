package api

// 20261219113849 signoff-joined-head: `POST /legion/v1/signoff` takes the owner's sign-off of a task
// that implements nothing where neither the step before it nor the task's pull request names a
// head: its passed head is then the head its join recorded, so the sign-off no longer fails for want
// of a commit where the step before it named none and the task has no pull request. A head the step
// or the pull request names stays the one passed. A task whose only step is the owner's acceptance
// is signed off too, and tells the next step no report; before, its sign-off failed. A task at
// `accepting` that still waits for the join of its needs is refused `409 SIGNOFF_JOIN_WAITING`,
// changing nothing and recording no sign-off; its words name the task and tell the architect to
// sign it off once that join lands. Taken, the sign-off would clear the join wait, and the merge
// and the retro would start on a branch that never took the needs' work. No request or answer
// shape changes, and no value table widens.
const signOffJoinedHeadContract = 20261219113849

func init() {
	registerEntry(contractEntry{id: signOffJoinedHeadContract, slug: "signoff-joined-head"})
}
