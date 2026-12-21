package record

import "github.com/sjawhar/legion/daemon/internal/claim"

// CapPrompt carries a kept prompt to an exact task agent. Task-input head notifications and
// rejected-review clarifications use this payload: Role is the step's role, Claim its worker's
// exact claim, and Body the whole message. A message does not end or restart a step.
// Every use must reach that agent: the daemon publishes it with keep to that topic, as it
// publishes a hook prompt (the daemon's capPrompt, through runRoleNotice), which starts a released
// role and writes the prompt on its issue with one alert when the role cannot take it or no
// session took it by the notice core's bound.
type CapPrompt struct {
	Role  claim.Role  `json:"role"`
	Claim claim.Token `json:"claim"`
	Body  string      `json:"body"`
}

func (CapPrompt) OutboxKind() OutboxKind { return OutboxKindCapPrompt }
