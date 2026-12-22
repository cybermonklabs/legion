package record

// TaskPullRequestsClose closes, as the implement App, each pull request Numbers names, of tasks
// removed from a plan, with Comment written once on each before its close. It leaves their branches
// intact. A retry after a lost answer looks for the marker kept in close_comments (CloseComment)
// before writing again. An already closed pull request requires no further write.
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
