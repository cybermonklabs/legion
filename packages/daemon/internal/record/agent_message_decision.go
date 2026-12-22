package record

// AgentMessageDecision is a person's decision on an ask a stopped agent opened, as the answer loop
// reads it from the Dispatch event: its id, who decided, where and what (AgentDecision's ID,
// Asker, Ref and Text), whether it is the person's answer of the ask rather than a reply on its
// thread, the ask's kind as the answer's event names it, and the issue the ask stands on, which
// say whether the parked-decision relay carries it instead (workflow.RelaysDecision). It is the
// one value of those fields: the loop's decision carries it beside the agent's conversation, and
// the loop's wake of the agent carries it unchanged.
//
// Relayed is whether the parked-decision relay (RelayParkedDecision) carries the decision itself,
// as the daemon judged it once, where the answer loop gave the decision to a released agent's
// wake: the relay acts when the person decides, so a held question that passes the decision on
// later passes it as that judgement says and does not judge the tree again, whose root may have
// gone to the backlog since.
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
