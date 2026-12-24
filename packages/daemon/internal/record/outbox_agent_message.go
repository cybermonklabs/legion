package record

import "github.com/sjawhar/legion/daemon/internal/claim"

type AgentMessage struct {
	Role     claim.Role            `json:"role"`
	Claim    claim.Token           `json:"claim,omitempty"`
	Session  string                `json:"session"`
	Text     string                `json:"text"`
	Decision *AgentMessageDecision `json:"decision,omitempty"`
	Report   *ReturnedReport       `json:"report,omitempty"`
}

type ReturnedReport struct {
	Run     string `json:"run"`
	Launch  uint64 `json:"launch"`
	Receipt string `json:"receipt"`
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
