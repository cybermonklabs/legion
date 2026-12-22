package record

import "github.com/sjawhar/legion/daemon/internal/claim"

// CapPrompt keeps instructions that the worker on a task's step needs to act on.
// Role is the step's role, Claim its worker's exact claim, and Body the whole message.
// Every use must reach that agent: the daemon publishes it with keep to that topic,
// as it publishes a hook prompt (the daemon's capPrompt, through publishKeptToRole), which wakes a
// role whose pod an idle release took and waits for a session of the role to hold its topic for up
// to an hour after the later of the row's making and the role's last ready (the daemon's
// keptRoleMessageEnded). It rides the role-message lane (LaneRoleMessage), so it waits behind no
// architect notice of its issue.
type CapPrompt struct {
	Role  claim.Role  `json:"role"`
	Claim claim.Token `json:"claim"`
	Body  string      `json:"body"`
}

func (CapPrompt) OutboxKind() OutboxKind { return OutboxKindCapPrompt }
