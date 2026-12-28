package record

import "github.com/cybermonklabs/legion/packages/daemon/internal/claim"

type CapPrompt struct {
	Role  claim.Role  `json:"role"`
	Claim claim.Token `json:"claim"`
	Body  string      `json:"body"`
}

func (CapPrompt) OutboxKind() OutboxKind { return OutboxKindCapPrompt }
