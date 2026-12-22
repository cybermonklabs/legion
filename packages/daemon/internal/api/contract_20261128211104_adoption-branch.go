package api

// 20261128211104 adoption-branch: the worker frame `adopt-working-copy` carried `branch` so
// the role's shim set the author on the task's working copy before its prompt. An omitted
// branch named the issue's own working copy. Otherwise the frame named the task's assigned
// branch, `legion/<KEY>.<part>`, including an assigned numbered branch. The daemon rejected
// names that were neither issue nor task branches rather than adopting the wrong working copy.
// At contract 20261221154702 (working-copy-command), the daemon stops sending this frame.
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
