package api

// 20261202015637 task-branch-adoption: the shim adopts the working copy of the
// task branch named in an adopt-working-copy frame. A frame without a branch
// still adopts the issue's working copy.
const taskBranchAdoptionContract = 20261202015637

// DaemonAPITaskBranchAdoption is the number this build gives the task-branch-adoption entry: the
// first contract whose issue pods' shim adopts a task's own branch. Each issue pod records the
// contract of the daemon that made it (`internal/runtime/sandbox`'s `contractAnnotation`), and a
// start of a step on a task's own branch waits for a live pod recorded below this number, or
// recording none, as DaemonAPIFloor holds a reviewer back from a pod below the floor
// (`sandbox.Contracts.BelowTaskBranch`).
func DaemonAPITaskBranchAdoption() int { return entryNumber(taskBranchAdoptionContract) }

func init() {
	registerEntry(contractEntry{id: taskBranchAdoptionContract, slug: "task-branch-adoption"})
}
