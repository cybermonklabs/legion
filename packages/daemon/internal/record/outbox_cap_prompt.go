package record

import "github.com/sjawhar/legion/daemon/internal/claim"

// CapPrompt is the review round cap's prompt to one agent of a task (workflow's recordRound and
// capPrompt): Role is the role of the agent's step, Claim the claim of the worker on that step,
// whose role topic the prompt is published to, and Body the whole of what the agent is told. The
// prompt asks the task's agents for work, one list of the findings still open and one final patch
// that closes it, so it must reach each of them: the daemon publishes it with keep to that topic,
// as it publishes a hook prompt (the daemon's capPrompt, through publishKeptToRole), which wakes a
// role whose pod an idle release took and waits for a session of the role to hold its topic for up
// to an hour after the later of the row's making and the role's last ready (the daemon's
// keptRoleMessageEnded). It rides the role-message lane (LaneRoleMessage), so it waits behind no
// architect notice of its issue.
//
// Its generation, entry and return count fence the prompt to the issue's entry after the cap's
// move (Fence). The fact's settle stamps that final entry, as for HookPrompt, so the cap's own
// move delivers it and a later move or return drops it.
type CapPrompt struct {
	Role       claim.Role  `json:"role"`
	Claim      claim.Token `json:"claim"`
	Body       string      `json:"body"`
	Generation uint64      `json:"generation,omitempty"`
	Entry      int64       `json:"entry,omitempty"`
	// Returns is the return count of the entry that queued the prompt, read from the outbox
	// column rather than from the payload (Fence.Returns).
	Returns int64 `json:"-"`
}

func (CapPrompt) OutboxKind() OutboxKind { return OutboxKindCapPrompt }
