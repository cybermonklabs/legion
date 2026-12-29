package record

type WaitDue struct {
	ID               string `json:"id"`
	DeclarationEvent int64  `json:"declarationEvent,omitempty"`
}

func (WaitDue) OutboxKind() OutboxKind { return OutboxKindWaitDue }
