package record

import (
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// CapPrompt keeps the review round cap's facts for one agent of a task. Role and Claim
// address its step's worker; Record builds the message published with keep on that claim's
// topic (the daemon's capPrompt, through publishKeptToRole). Its row waits on the role-message
// lane for up to an hour after the later of its making and the role's last ready, or while a
// wake is coming. Body is only the text an earlier release queued, published unchanged once.
type CapPrompt struct {
	Role    claim.Role             `json:"role"`
	Claim   claim.Token            `json:"claim"`
	Issue   string                 `json:"issue,omitempty"`
	Task    string                 `json:"task,omitempty"`
	Cap     int                    `json:"cap,omitempty"`
	Counted int                    `json:"counted,omitempty"`
	Agents  []texts.CapPromptAgent `json:"agents,omitempty"`
	Writers []claim.Role           `json:"writers,omitempty"`
	Body    string                 `json:"body,omitempty"`
}

func (CapPrompt) OutboxKind() OutboxKind { return OutboxKindCapPrompt }

// Record is the cap prompt the runner publishes, from the facts the row kept.
func (p CapPrompt) Record() texts.CapPromptRecord {
	return texts.CapPromptRecord{RoleHead: texts.RoleHead{Kind: texts.CapPrompt, Issue: p.Issue},
		Task: p.Task, Cap: p.Cap, Counted: p.Counted, Agents: p.Agents, Writers: p.Writers}
}
