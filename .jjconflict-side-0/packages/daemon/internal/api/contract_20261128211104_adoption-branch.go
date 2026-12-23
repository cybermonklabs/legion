package api

// 20261128211104 adoption-branch: the worker frame `adopt-working-copy`, which a daemon of this
// entry up to the working-copy-command entry (20261221154702) sends a role's shim to set the author
// of a working copy before a phase task's prompt, gains `branch`: the branch of the task whose
// working copy the shim adopts. It is absent for the issue's own working copy, the shim's own
// workspace, and otherwise names a branch of a task of the issue's plan, `legion/<KEY>.<part>`
// (claim.TaskBranch, claim.TaskBranchOfGive); such a daemon refuses to send a branch that is the
// branch of no issue and of no task (claim.BranchTask), since the shim decides from it which
// working copy the adoption is of. Why: each task of an owner's plan is to work in a working copy of
// its own, beside the issue's, and its worker's commits are authored in that working copy, so the
// adoption must name it. From the working-copy-command entry on, the daemon sends no such frame.
//
// A frame with no branch is byte for byte the frame of the release before (the key is
// `omitempty`), so a shim built before this entry reads it as it always has. At this entry the
// daemon sends no branch at all, since it takes no plan of more than one
// task, and the shim adopts the issue's own working copy alone: it refuses a frame that names a
// task's branch, answering ok false, rather than adopt the issue's working copy for it, and makes no
// working copy of a task. A task's branch is adopted, in that task's own working copy, from a later
// release on. The number moves because the image probe pairs a daemon with a worker image by it, so
// a daemon at or above this entry boots only on an image whose shim reads the key, before any
// daemon sends a branch. No route, no request, no key or value of any answer of the HTTP API and no
// row of any table moves.
const adoptionBranchContract = 20261128211104

func init() {
	registerEntry(contractEntry{id: adoptionBranchContract, slug: "adoption-branch"})
}
