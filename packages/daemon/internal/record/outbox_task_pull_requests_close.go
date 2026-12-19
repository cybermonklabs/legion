package record

// TaskPullRequestsClose closes, as the implement App, each pull request Numbers names, of tasks of
// the row's issue, with Comment on each before its close. GitHub leaves the pull request of a task
// that does not merge open once the work it holds merged in the pull request of the task that
// merges, so that merge queues one row for the others it finds open, with the comment
// `Merged in #<n>.` (workflow's closeOtherTaskPullRequests). A row with the comment `Task <id> was
// removed from the plan.` closes the pull request of a removed task; the workflow queues none, since
// it refuses a version that removes a task with a pull request (workflow's compareVersion), and such
// a row already in an outbox still runs. A pull request GitHub shows closed already is done, so a
// row that runs again closes nothing more.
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
