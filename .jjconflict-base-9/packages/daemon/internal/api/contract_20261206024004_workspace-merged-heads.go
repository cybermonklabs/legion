package api

// 20261206024004 workspace-merged-heads: the `workspace-work` frame (`shimwire.WorkspaceWork`),
// which the daemon sends a role's shim and a pod's launcher, gains `mergedHeads`, the final heads of
// the issue's merged pull requests that the issue's record names (`store.Store.MergedHeads`), and
// the shim's and the launcher's reads leave each head and its ancestors out of the work they
// count. A squash merge leaves a pull request's final head on no branch of origin once GitHub
// deletes the branch, while the pod's clone keeps it visible, so without the heads a working copy
// left on one reads as work that origin does not hold, and that read keeps the pod.
//
// The skew moves no HTTP request or answer: a shim or a launcher below this entry ignores the
// member and counts such a head as work, and a daemon below it sends none, which a shim or a
// launcher of this entry reads as a frame that names no head. An issue pod made below this entry
// runs such a shim and launcher for its whole life, so the daemon reads the pod's record of its
// maker against this entry (DaemonAPIWorkspaceMergedHeads) and replaces the pod where the issue's
// record names a merged head.
const workspaceMergedHeadsContract = 20261206024004

func DaemonAPIWorkspaceMergedHeads() int { return entryNumber(workspaceMergedHeadsContract) }

func init() {
	registerEntry(contractEntry{id: workspaceMergedHeadsContract, slug: "workspace-merged-heads"})
}
