package record

type WaitDue struct {
	ID string `json:"id"`
}

func (WaitDue) OutboxKind() OutboxKind { return OutboxKindWaitDue }
