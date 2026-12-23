package record

type TaskPullRequestsClose struct {
	Generation uint64 `json:"generation"`
	Numbers    []int  `json:"numbers"`
	Comment    string `json:"comment"`
}

func (TaskPullRequestsClose) OutboxKind() OutboxKind { return OutboxKindTaskPullRequestsClose }
