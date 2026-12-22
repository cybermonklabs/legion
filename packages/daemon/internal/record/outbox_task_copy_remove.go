package record

// Pending TaskCopyRemove rows still run even though plan registration no longer queues them.
// A task on the issue's branch shares the issue's working copy, which only WorkspaceRemove can
// delete. A delayed row must not remove a checkout another task has since acquired.
type TaskCopyRemove struct {
	Task   string `json:"task"`
	Branch string `json:"branch"`
}

func (TaskCopyRemove) OutboxKind() OutboxKind { return OutboxKindTaskCopyRemove }
