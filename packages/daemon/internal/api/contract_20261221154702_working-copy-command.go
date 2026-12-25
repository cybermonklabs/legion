package api

// 20261221154702 working-copy-command: a task's delivery changes no working copy. The daemon
// sends a role's shim no adopt-working-copy and no start-at-branch frame, and a shim of this entry
// or above answers neither: it passes both from an older daemon to Oh My Pi as frames it does not
// know, and changes no working copy for them. Oh My Pi refuses each as a command it does not know,
// and the older daemon, which sent each ahead of a task's prompt, reads that refusal as its shim's:
// it charges a refused adoption against the prompt budget, so the claim fails once that budget is
// spent, and it holds a task whose start was refused, unsent and charged nothing, and tells the
// owning architect. So that daemon delivers to a role this shim runs no phase task of a committing
// role and no task of a next change on the issue's own branch, and a way back to it relaunches
// every role this release launched on the older image. The role makes a task's own working copy
// (`legion working-copy --branch <task branch>`, which runs the provisioning the shim's adoption
// ran), or starts its working copy at a next change's branch (`--base` and `--merged-head`, the
// start the shim's start-at-branch ran), itself, in its own turn. Its task text offers the first
// for a task on its own branch, a task of a next change among them, and names the second for each
// task of a next change on the issue's own branch, legion/<KEY>. No pod waits for this entry, and a
// start of a task on its own branch no longer waits for a pod whose shim can adopt that branch (the
// task-branch-adoption entry's start wait): the start needs nothing of the pod's shim. The task
// text gives each command its plain-jj form beside it, which a role on an image whose `legion`
// lacks the command runs instead. No route, key or table row moves.
const workingCopyCommandContract = 20261221154702

func init() {
	registerEntry(contractEntry{id: workingCopyCommandContract, slug: "working-copy-command"})
}
