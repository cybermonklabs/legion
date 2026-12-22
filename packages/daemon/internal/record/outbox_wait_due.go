package record

// WaitDue is the durable timer of one declaration. The id resolves its exact stored run;
// no run reference is fabricated from timer coordinates.
type WaitDue struct {
	ID string `json:"id"`
}

func (WaitDue) OutboxKind() OutboxKind { return OutboxKindWaitDue }
