package api

// 20261214113738 working-copy-command: a task's delivery changes no working copy. The daemon
// sends a role's shim no adopt-working-copy and no start-at-branch frame, and a shim of this entry
// or above answers neither: it passes both to Oh My Pi as frames it does not know, and changes no
// working copy for them. The role makes its task's working copy, or
// starts the issue's at a next change's branch, by running `legion working-copy`, which the first
// line of its task names; so the worker image must carry a `legion` of this entry or above, and a
// rollback to a daemon that sends the two frames needs the image rolled back with it. No route,
// key or table row moves.
const workingCopyCommandContract = 20261214113738

func init() {
	registerEntry(contractEntry{id: workingCopyCommandContract, slug: "working-copy-command"})
}
