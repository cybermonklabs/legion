package record

// OwnerMergePrepare keeps the verified join and the branch and base selected for its merge.
type OwnerMergePrepare struct {
	Join   OwnerJoin `json:"join"`
	Branch string    `json:"branch"`
	Base   string    `json:"base"`
}

func (OwnerMergePrepare) OutboxKind() OutboxKind { return OutboxKindOwnerMergePrepare }

// OwnerPullRequestOpen is queued after the prepared head's branch attribution is committed.
type OwnerPullRequestOpen struct {
	Prepare OwnerMergePrepare `json:"prepare"`
	Head    string            `json:"head"`
}

func (OwnerPullRequestOpen) OutboxKind() OutboxKind { return OutboxKindOwnerPullRequestOpen }
