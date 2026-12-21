package record

import "github.com/sjawhar/legion/daemon/internal/claim"

type TakeInWrite struct {
	Operation string      `json:"operation"`
	Architect claim.Token `json:"architect"`
}

func (TakeInWrite) OutboxKind() OutboxKind { return OutboxKindTakeIn }
