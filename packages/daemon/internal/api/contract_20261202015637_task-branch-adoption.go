package api

// 20261202015637 task-branch-adoption: the shim adopts the working copy of the
// task branch named in an adopt-working-copy frame. A frame without a branch
// still adopts the issue's working copy.
const taskBranchAdoptionContract = 20261202015637

// DaemonAPITaskBranchAdoption is the number this build gives the task-branch-adoption entry. Each
// issue pod records the contract of the daemon that made it (`internal/runtime/sandbox`'s
// `contractAnnotation`), and a pod made at or above this number runs an Oh My Pi known to take
// --resume-in-cwd, which a resume in such a pod passes (`sandbox.Contracts.ResumeInCWD`,
// `sandbox.Contracts.BelowResumeInCWD`).
func DaemonAPITaskBranchAdoption() int { return entryNumber(taskBranchAdoptionContract) }

func init() {
	registerEntry(contractEntry{id: taskBranchAdoptionContract, slug: "task-branch-adoption"})
}
