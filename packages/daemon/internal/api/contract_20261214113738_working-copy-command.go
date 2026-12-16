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

// DaemonAPIWorkingCopyCommand is the number this build gives the working-copy-command entry: the
// first contract whose issue pods' `legion` runs `legion working-copy`. Each issue pod records the
// contract of the daemon that made it (`internal/runtime/sandbox`'s `contractAnnotation`), and a
// start whose task names that command waits for a live pod recorded below this number, or
// recording none (`sandbox.Contracts.BelowWorkingCopy`).
func DaemonAPIWorkingCopyCommand() int { return entryNumber(workingCopyCommandContract) }

func init() {
	registerEntry(contractEntry{id: workingCopyCommandContract, slug: "working-copy-command"})
}
