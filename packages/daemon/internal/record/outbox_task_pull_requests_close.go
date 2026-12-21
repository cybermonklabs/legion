package record

// TaskPullRequestsClose closes, as the implement App, each pull request Numbers names, of tasks of
// the row's issue, with Comment on each before its close. GitHub leaves the pull request of a task
// that does not merge open once the work it holds merged in the pull request of the task that
// merges. A merge into the issue's base, or a later merge that brings the work from another
// issue's branch into that base, queues one row with `Merged in #<n>.` for the other open pull
// requests. Rows queued by earlier releases to close a removed task's pull request still run.
// A retry skips each pull request GitHub already shows closed.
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
