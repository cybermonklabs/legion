package record

// TaskPullRequestsClose is the payload of queued task pull request closures. It names the pull
// requests and the comment the implement App writes before closing each open request. A retry
// after a lost answer checks the marker in close_comments (CloseComment) before writing again.
// The payload stays decodable for rows already queued after task removal or another task's merge;
// neither event queues a new close.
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
