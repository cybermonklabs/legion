package record

type WaitDue struct {
	ID               string `json:"id"`
	DeclarationEvent int64  `json:"declarationEvent,omitempty"`
	IssueCheck       bool   `json:"issueCheck,omitempty"`
	ResultEvent      int64  `json:"resultEvent,omitempty"`
}

func (WaitDue) OutboxKind() OutboxKind { return OutboxKindWaitDue }
