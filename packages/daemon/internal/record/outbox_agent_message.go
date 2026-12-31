package record

import (
	"encoding/json"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

type AgentMessage struct {
	Role     claim.Role            `json:"role"`
	Claim    claim.Token           `json:"claim,omitempty"`
	Session  string                `json:"session"`
	Start    bool                  `json:"start,omitempty"`
	Text     string                `json:"text"`
	Decision *AgentMessageDecision `json:"decision,omitempty"`
	Holds    *StartHolds           `json:"holds,omitempty"`
}

// StartHolds is what the send of a start's words reads again: the wait, step, look and retro that the start was
// written for, the news of the approved design that the words carry, and what the step guidance of a retro reads.
// Words without it pass each check and are sent as they are stored.
type StartHolds struct {
	WaitID          string          `json:"waitId,omitempty"`
	Phase           phase.Phase     `json:"phase,omitempty"`
	Generation      uint64          `json:"generation,omitempty"`
	Entry           int64           `json:"entry,omitempty"`
	PlanTask        string          `json:"planTask,omitempty"`
	OwnerStep       *NoticeStep     `json:"ownerStep,omitempty"`
	CheckLook       int             `json:"checkLook,omitempty"`
	CheckOpenedAt   time.Time       `json:"checkOpenedAt,omitzero"`
	LookID          string          `json:"lookId,omitempty"`
	RetroRun        uint64          `json:"retroRun,omitempty"`
	RetroWake       bool            `json:"retroWake,omitempty"`
	News            json.RawMessage `json:"news,omitempty"`
	NewsOnly        bool            `json:"newsOnly,omitempty"`
	RoundNamed      bool            `json:"roundNamed,omitempty"`
	PhaseAssignment bool            `json:"phaseAssignment,omitempty"`
}

type AgentMessageDecision struct {
	ID       string `json:"id"`
	Asker    string `json:"asker"`
	Ref      string `json:"ref"`
	Text     string `json:"text"`
	Answered bool   `json:"answered,omitempty"`
	AskKind  string `json:"askKind,omitempty"`
	AskIssue string `json:"askIssue,omitempty"`
	Relayed  bool   `json:"relayed,omitempty"`
}

func (AgentMessage) OutboxKind() OutboxKind { return OutboxKindAgentMessage }
