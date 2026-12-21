package api

// 20261221154702 working-copy-command: a task's delivery changes no working copy. The daemon
// sends a role's shim no adopt-working-copy and no start-at-branch frame, and a shim of this entry
// or above answers neither: it passes both from an older daemon to Oh My Pi as frames it does not
// know, and changes no working copy for them. The role makes a task's own working copy, or starts
// its working copy at a next change's branch, itself, in its own turn, by running `legion
// working-copy`, which its task text offers for a task on its own branch and names for each task
// of a next change. No pod waits for this entry. No route, key or table row moves.
const workingCopyCommandContract = 20261221154702

func init() {
	registerEntry(contractEntry{id: workingCopyCommandContract, slug: "working-copy-command"})
}
