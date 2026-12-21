package record

type TakeInWrite struct {
	Operation string `json:"operation"`
}

func (TakeInWrite) OutboxKind() OutboxKind { return OutboxKindTakeIn }
