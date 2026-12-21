package record

import "github.com/sjawhar/legion/daemon/internal/claim"

// AgentMessage is one message for an agent of the issue whose claim the daemon released (an idle
// release of its issue pod, or a project's pause, which suspends a claim the same way), which the
// answer loop does not answer for it: a person's decision on its ask; every other Dispatch event
// that reached it, asks it nothing and is no act of its own session (a message, comment or reply,
// an edit or resolution of one, the answer to, a reply on, or the resolution or edit of an ask it
// follows but did not open, a hand-back, a claim, an issue event or a delivery receipt); a message
// of a source no agent answers; a question whose reply the loop does not post; and the loop's own
// answer to it as an asker. Role is the agent's role on the row's issue, Claim its own claim token,
// including a numbered agent's, and Session the session the message was handed off for. An older
// row with no Claim means the role's own token: read it with ClaimOrOwn(project, issue, row.Role,
// row.Claim). Text is the whole of what the agent is told: the message as it would have read it,
// and, when the loop already answered a question in that message, the sentence that says where.
// Decision is the person's decision on the agent's ask the message carries, as the loop's wake of the agent
// carries it, absent for a message that carries none and for every row a daemon before the field
// queued, which decodes as before.
//
// Unlike RoleMessage it is for waking a released claim and holding the message until a session of
// the role takes it, as a merge-queue removal does (internal/daemon's deliverHeld): the message is
// a person's or an agent's own, which nothing else repeats, and a kept copy lives one hour from
// its publish, which a wake the pacing or a pause holds can outlast. It is to end undelivered once
// the role's claim has failed or retired, or once the issue has left the workflow or its tree
// lingers, since no wake brings the claim back then; a decision it carries is then to go to the
// architect or the controller as the agent-decision notice of an agent that is not released, so
// it reaches someone.
type AgentMessage struct {
	Role     claim.Role            `json:"role"`
	Claim    claim.Token           `json:"claim,omitempty"`
	Session  string                `json:"session"`
	Text     string                `json:"text"`
	Decision *AgentMessageDecision `json:"decision,omitempty"`
}

// AgentMessageDecision is a person's decision on an ask a stopped agent opened, as the answer loop
// reads it from the Dispatch event: its id, who decided, where and what (AgentDecision's ID,
// Asker, Ref and Text), whether it is the person's answer of the ask rather than a reply on its
// thread, the ask's kind as the answer's event names it, and the issue the ask stands on, which
// say whether the parked-decision relay carries it instead (workflow.RelaysDecision). It is the
// one value of those fields: the loop's decision carries it beside the agent's conversation, and
// the loop's wake of the agent and an agent_message row carry it unchanged, whose issue, role and
// session are the agent's.
//
// Relayed is whether the parked-decision relay (RelayParkedDecision) carries the decision itself,
// as the daemon judged it once, where the answer loop gave the decision to a released agent's
// wake: the relay acts when the person decides, so a row or a held question that passes the
// decision on later passes it as that judgement says and does not judge the tree again, whose root
// may have gone to the backlog since.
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
