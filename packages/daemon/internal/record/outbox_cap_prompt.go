package record

import "github.com/sjawhar/legion/daemon/internal/claim"

// CapPrompt is the review round cap's prompt to one agent of a task (workflow's recordRound and
// capPrompt): Role is the role of the agent's step, Claim the claim of the worker on that step,
// whose role topic the prompt is published to, and Body the whole of what the agent is told. The
// prompt asks the task's agents for work, a revised plan that answers every finding and that they
// then finish together in place of another review round, so it must reach each of them: the daemon
// publishes it with keep to that topic, as it publishes a hook prompt (the daemon's capPrompt,
// through publishKeptToRole), which wakes a role whose pod an idle release took and waits for a
// session of the role to hold its topic for up to an hour after the later of the row's making and
// the role's last ready (the daemon's keptRoleMessageEnded). It rides the role-message lane
// (LaneRoleMessage), so it waits behind no architect notice of its issue.
type CapPrompt struct {
	Role  claim.Role  `json:"role"`
	Claim claim.Token `json:"claim"`
	Body  string      `json:"body"`
}

func (CapPrompt) OutboxKind() OutboxKind { return OutboxKindCapPrompt }
