package api

// 20261221154702 working-copy-command: a task's delivery changes no working copy. The daemon
// sends a role's shim no adopt-working-copy and no start-at-branch frame, and a shim of this entry
// or above answers neither: it passes both from an older daemon to Oh My Pi as frames it does not
// know, and changes no working copy for them. The role makes a task's own working copy (`legion
// working-copy --branch <task branch>`, which runs the provisioning the shim's adoption ran), or
// starts its working copy at a next change's branch (`--base` and `--merged-head`, the start the
// shim's start-at-branch ran), itself, in its own turn; its task text offers the first for a task
// on its own branch and names the second for each task of a next change. No pod waits for this
// entry, and a start of a task on its own branch no longer waits for a pod whose shim can adopt
// that branch (the task-branch-adoption entry's start wait): the start needs nothing of the pod's
// shim. The task text gives each command its plain-jj form beside it, which a role on an image
// whose `legion` lacks the command runs instead. No route, key or table row moves.
const workingCopyCommandContract = 20261221154702

func init() {
	registerEntry(contractEntry{id: workingCopyCommandContract, slug: "working-copy-command"})
}
