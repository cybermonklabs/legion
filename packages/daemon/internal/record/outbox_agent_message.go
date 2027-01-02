package record

import "github.com/sjawhar/legion/daemon/internal/claim"

type AgentMessage struct {
	Role       claim.Role            `json:"role"`
	Claim      claim.Token           `json:"claim,omitempty"`
	Session    string                `json:"session"`
	Generation uint64                `json:"generation,omitempty"`
	Start      bool                  `json:"start,omitempty"`
	Text       string                `json:"text"`
	Decision   *AgentMessageDecision `json:"decision,omitempty"`
	Of         *StartOf              `json:"of,omitempty"`
}

// StartOf is a start whose text is not written yet: the message's first publication holds the text once it is.
// News says that the start also carries the news its agent is owed.
type StartOf struct {
	Agent   claim.Token      `json:"agent"`
	News    bool             `json:"news,omitempty"`
	Request SuperviseRequest `json:"request"`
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
