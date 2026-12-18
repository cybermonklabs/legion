package record

// TaskPullRequestBase moves, as the implement App, pull request Number, the own pull request of
// Task of the row's issue, onto Base: the base its task reads now (StoredPlan.BaseOf). A task that
// needs a task that merges by itself bases its pull request on that need's branch while the need is
// unmerged, and on the default branch once the need's merge is on main (R12); the merge of the need
// queues one row for each such pull request open on another base (workflow's endTaskAtMerge). A
// pull request GitHub shows closed, or on Base already, is done, so a row that runs again moves
// nothing more, and a row of an earlier generation finishes without acting.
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
