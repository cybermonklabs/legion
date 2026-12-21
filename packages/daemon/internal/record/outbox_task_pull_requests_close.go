package record

// TaskPullRequestsClose closes, as the implement App, each pull request Numbers names, of tasks of
// the row's issue, with Comment on each before its close. GitHub leaves the pull request of a task
// that does not merge open once the work it holds merged in the pull request of the task that
// merges, and leaves open the pull request of a task a later version of the plan removed. The merge
// of the pull request of the task that merges, into a branch that is not another issue's
// (PullRequest.MergedIntoIssueBase), or the later merge that carries its merge into another issue's
// branch on to such a branch, queues one row for the others it finds open, with the comment
// `Merged in #<n>.`, and a version that removes a task queues one for its pull request, with the
// comment `Task <id> was removed from the plan.` (workflow's closeOtherTaskPullRequests,
// closeOtherTasksOnceCarried and closeRemovedPullRequests). A pull request GitHub shows closed
// already is done, so a row that runs again, or a second row of the same carried merge, closes
// nothing more.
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
