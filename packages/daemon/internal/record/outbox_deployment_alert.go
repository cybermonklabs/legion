package record

import "github.com/sjawhar/legion/daemon/internal/claim"

type DeploymentAlert struct {
	Kind   NoticeKind `json:"kind"`
	Role   claim.Role `json:"role,omitempty"`
	Reason string     `json:"reason"`
}

func (DeploymentAlert) OutboxKind() OutboxKind { return OutboxKindDeploymentAlert }
