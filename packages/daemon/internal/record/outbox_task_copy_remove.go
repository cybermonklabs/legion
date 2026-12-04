package record

// TaskCopyRemove removes the working copy of a task that a later version of the plan of the row's
// issue removed: the jj workspace on the task's branch beside the issue's own working copy, on the
// daemon's host (the workspace package's TaskDir). It runs on the lifecycle lane, one at a time
// with the issue's starts, its stops and its workspace's removal. Branch is the branch the removed
// task held, and never the issue's own: the task that holds that branch works in the issue's own
// working copy, which only the issue's removal takes (WorkspaceRemove). A generation gives a
// branch name to one task (Store.AssignTaskBranch), so a task the version adds back takes a
// branch, and a working copy, of its own.
type TaskCopyRemove struct {
	// Generation is the issue generation of the version that removed the task.
	Generation uint64 `json:"generation"`
	// Task is the id of the task the version removed, as the plan's rows named it.
	Task string `json:"task"`
	// Branch is the branch the removed task held (PlanTask.BranchOf).
	Branch string `json:"branch"`
}

func (TaskCopyRemove) OutboxKind() OutboxKind { return OutboxKindTaskCopyRemove }
