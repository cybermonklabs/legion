package record

type TaskCopyRemove struct {
	Task   string `json:"task"`
	Branch string `json:"branch"`
}

func (TaskCopyRemove) OutboxKind() OutboxKind { return OutboxKindTaskCopyRemove }
