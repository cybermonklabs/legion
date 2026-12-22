package record

// TaskPullRequestsClose closes each open pull request in Numbers as the implement App without
// removing its branch. It writes Comment once per pull request before closing it; a retry looks
// for the marker kept in close_comments (CloseComment) before writing again. Rows queued by
// earlier releases still run, whether a merge or a plan that removed a task queued them.
type TaskPullRequestsClose struct {
	// Generation is the issue generation the pull requests were recorded at. A row of an earlier
	// generation finishes without acting.
	Generation uint64 `json:"generation"`
	// Numbers is the number of each pull request the row closes, in the order it closes them.
	Numbers []int `json:"numbers"`
	// Comment is what the row writes on each pull request before it closes it.
	Comment string `json:"comment"`
}

func (TaskPullRequestsClose) OutboxKind() OutboxKind { return OutboxKindTaskPullRequestsClose }
