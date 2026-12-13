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
	Role            claim.Role             `json:"role"`
	Claim           claim.Token            `json:"claim"`
	Issue           string                 `json:"issue,omitempty"`
	Task            string                 `json:"task,omitempty"`
	Cap             int                    `json:"cap,omitempty"`
	Counted         int                    `json:"counted,omitempty"`
	Agents          []texts.CapPromptAgent `json:"agents,omitempty"`
	Remedy          []claim.Agent          `json:"remedy,omitempty"`
	PlanningUnnamed bool                   `json:"planning_unnamed,omitempty"`
	NoPlanningStep  bool                   `json:"no_planning_step,omitempty"`
	Finishers       []claim.Agent          `json:"finishers,omitempty"`
	// LegacyWriters accepts a queued structured cap from before the revised-plan remedy.
	LegacyWriters []claim.Role `json:"writers,omitempty"`
	Body          string       `json:"body,omitempty"`
}

func (CapPrompt) OutboxKind() OutboxKind { return OutboxKindCapPrompt }

// Record keeps empty recipient groups as arrays rather than null.
func (p CapPrompt) Record() texts.CapPromptRecord {
	agents, remedy, finishers := p.Agents, p.Remedy, p.Finishers
	if agents == nil {
		agents = []texts.CapPromptAgent{}
	}
	if remedy == nil {
		remedy = []claim.Agent{}
	}
	if finishers == nil {
		finishers = []claim.Agent{}
	}
	return texts.CapPromptRecord{RoleHead: texts.RoleHead{Kind: texts.CapPrompt, Issue: p.Issue},
		Task: p.Task, Cap: p.Cap, Counted: p.Counted, Agents: agents, Remedy: remedy,
		PlanningUnnamed: p.PlanningUnnamed, NoPlanningStep: p.NoPlanningStep, Finishers: finishers}
}
