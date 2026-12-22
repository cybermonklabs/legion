package record

// TaskCopyRemove removes the working copy of a task that a later version of the plan of the row's
// issue removed: the jj workspace on the task's branch beside the issue's own working copy, on the
// daemon's host (the workspace package's TaskDir). The workflow queues none, since it refuses a
// version that removes a task with a branch of its own (workflow's compareVersion); the kind stays
// so that a row already in an outbox runs. It runs on the lifecycle lane, one at a time with the
// issue's starts, its stops and its workspace's removal. Branch is the branch the removed task
// held, and never the issue's own: the task that holds that branch works in the issue's own working
// copy, which only the issue's removal takes (WorkspaceRemove). If another task already uses the
// same branch, the removal leaves its checkout in place.
type TaskCopyRemove struct {
	// Task is the id of the task the version removed, as the plan's rows named it.
	Task string `json:"task"`
	// Branch is the branch the removed task held (PlanTask.BranchOf).
	Branch string `json:"branch"`
}

func (TaskCopyRemove) OutboxKind() OutboxKind { return OutboxKindTaskCopyRemove }
