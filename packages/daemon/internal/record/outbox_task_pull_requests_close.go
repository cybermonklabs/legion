package record

// TaskPullRequestsClose closes, as the implement App, each pull request Numbers names, of tasks of
// the row's issue, with Comment written once on each before its close: the comment's key is kept in
// close_comments before it is sent (CloseComment), and a run after an answer that was lost reads the
// pull request's comments for the key's marker before it writes again. GitHub leaves the pull
// request of a task that does not merge open once the work it holds merged in the pull request of
// the task that merges, and leaves open the pull request of a task a later version of the plan
// removed. The merge of the pull request of the task that merges queues one row for the others it
// finds open, with the comment `Merged in #<n>.`, and a version that removes a task queues one for
// its pull request, with the comment `Task <id> was removed from the plan.` (workflow's
// closeOtherTaskPullRequests and closeRemovedPullRequests). A pull request GitHub shows closed
// already is done, so a row that runs again closes nothing more.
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
