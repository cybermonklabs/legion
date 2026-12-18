package record

// TaskCopyRemove removes the working copies of a task that a later version of the plan of the row's
// issue removed: each agent session's jj workspace on the task's branch beside the issue's
// workspace, on the daemon's host (the workspace package's TaskLocations). It runs on the
// lifecycle lane, one at a time with the issue's starts, its stops and its workspace's removal.
// Branch is the branch the removed task held, and never the issue's own, whose copies only the
// issue's removal takes (WorkspaceRemove). A generation gives a
// branch name to one task (Store.AssignTaskBranch), so a task the version adds back takes a
// branch, and a working copy, of its own.
type TaskCopyRemove struct {
	// Task is the id of the task the version removed, as the plan's rows named it.
	Task string `json:"task"`
	// Branch is the branch the removed task held (PlanTask.BranchOf).
	Branch string `json:"branch"`
}

func (TaskCopyRemove) OutboxKind() OutboxKind { return OutboxKindTaskCopyRemove }
