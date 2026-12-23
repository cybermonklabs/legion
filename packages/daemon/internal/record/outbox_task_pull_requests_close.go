package record

// TaskPullRequestsClose closes, as the implement App, each pull request Numbers names, of tasks of
// the row's issue, with Comment written once on each before its close. A retry after a lost answer
// looks for the marker kept in close_comments (CloseComment) before writing again.
// A merge into a branch that is not another issue's, or a later merge that carries it to such a
// branch (PullRequest.MergedIntoIssueBase), queues a row for the other tasks' open pull requests.
// Rows queued by earlier releases to close a removed task's pull request still run. An already
// closed pull request requires no further write.
type TaskPullRequestsClose struct {
	Generation uint64 `json:"generation"`
	Numbers    []int  `json:"numbers"`
	Comment    string `json:"comment"`
}

func (TaskPullRequestsClose) OutboxKind() OutboxKind { return OutboxKindTaskPullRequestsClose }
