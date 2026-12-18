package record

// TaskPullRequestBase moves pull request Number, the own pull request of Task of the row's issue,
// onto Base. This release queues none.
type TaskPullRequestBase struct {
	// Generation is the issue generation the pull request was recorded at.
	Generation uint64 `json:"generation"`
	// Task is the task whose own pull request the row moves.
	Task string `json:"task"`
	// Number is the number of that pull request.
	Number int `json:"number"`
	// Base is the branch the row moves it onto.
	Base string `json:"base"`
}

func (TaskPullRequestBase) OutboxKind() OutboxKind { return OutboxKindTaskPullRequestBase }
