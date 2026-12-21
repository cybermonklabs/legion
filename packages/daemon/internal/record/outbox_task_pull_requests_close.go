package record

// TaskPullRequestsClose closes task pull requests after plan removal (Numbers), or when GitHub
// confirms that the carrier absorbed their current heads (Candidates and AbsorbedBy).
type TaskPullRequestsClose struct {
	// Generation is the issue generation the pull requests were recorded at. A row of an earlier
	// generation finishes without acting.
	Generation uint64           `json:"generation"`
	Numbers    []int            `json:"numbers,omitempty"`
	Candidates []int            `json:"candidates,omitempty"`
	AbsorbedBy *TaskMergeSource `json:"absorbedBy,omitempty"`
	Comment    string           `json:"comment"`
}

// TaskMergeSource names the task's own merge and the final same-repository commit that carried
// it into a branch outside the issue stack. The two pull request numbers can be equal.
type TaskMergeSource struct {
	Repo          string `json:"repo"`
	MergeNumber   int    `json:"mergeNumber"`
	CarrierNumber int    `json:"carrierNumber"`
	CarrierSHA    string `json:"carrierSha"`
}

func (TaskPullRequestsClose) OutboxKind() OutboxKind { return OutboxKindTaskPullRequestsClose }
