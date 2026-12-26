package api

// 20261219182747 provision-virtual: an issue pod's init container, `legion workspace-init
// provision`, takes two new flags, `--virtual` and `--listing whole|lazy` (`--listing` only with
// `--virtual`, whole when absent). With `--virtual` it makes the issue's workspace a virtual one
// (workspace.ProvisionVirtual): it asks vwsd, the pod's `vws` sidecar, for its state on
// /vws/run/admin/admin.sock; fills a shallow clone with no blobs from GitHub (the default branch's
// head, the issue branch's own commits) and finds the issue's fork point with the default branch,
// from the default branch's commits fetched from the git cache with no tree where the branch
// merged it more than once; has vwsd mount the fork point's tree at
// /vws/workspaces/<owner>/<repo>/<issue key, lower-cased>, listed as --listing says; and registers
// the workspace with `jj workspace add --working-copy vws`, which writes only what the issue's
// commit changes, with no git worktree entry and no file monitor. A sidecar that is not READY, a
// branch with no one fork point, or a mount vwsd refuses gives the pod the checkout at
// /legion/workspaces/… instead, with the virtual path a symlink to it, and the init log says
// `virtual workspace unavailable (<reason>); checking out` and `virtual-miss reason=<reason>`.
// Without `--virtual` provisioning is unchanged.
//
// The daemon names `--virtual` only in the pods the virtual-workspace-pod entry makes virtual, and
// a pod keeps the image it was made with, whose `legion` is the daemon's. No pod made before this
// entry passes either flag, and no request, answer or state key moves, so the fixture holds no
// change, nothing is served down and the floor does not move.
const provisionVirtualContract = 20261219182747

func init() {
	registerEntry(contractEntry{id: provisionVirtualContract, slug: "provision-virtual"})
}
