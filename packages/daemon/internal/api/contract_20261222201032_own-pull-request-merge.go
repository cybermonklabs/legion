package api

// 20261222201032 own-pull-request-merge: `POST /legion/v1/handoff/complete` treats a
// failed task's own merged pull request as merged work regardless of its target branch.
// A late failure of that work still records a defect and does not move any step.
// The architect, not the daemon, decides what a merge into a different branch means
// for the issue. No request or answer shape changes.
const ownPullRequestMergeContract = 20261222201032

func init() {
	registerEntry(contractEntry{id: ownPullRequestMergeContract, slug: "own-pull-request-merge"})
}
