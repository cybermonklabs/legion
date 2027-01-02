package record

// WaitDue is the time of a declared wait. SourceIssue is the issue of the task that waits, where another issue's team works
// on it: the row is then the team's.
type WaitDue struct {
	ID               string `json:"id"`
	DeclarationEvent int64  `json:"declarationEvent,omitempty"`
	SourceIssue      string `json:"sourceIssue,omitempty"`
}

func (WaitDue) OutboxKind() OutboxKind { return OutboxKindWaitDue }
