package record

import "github.com/sjawhar/legion/daemon/internal/claim"

type WaitDue struct {
	ID    string      `json:"id"`
	Claim claim.Token `json:"claim,omitempty"`
}

func (WaitDue) OutboxKind() OutboxKind { return OutboxKindWaitDue }
