package apicode

// AgentDecisionTooLarge refuses a decision whose long choices take more parts than one decision
// may ask (agentloop.MaxParts): the state is too long for so many options. Nothing is sent to the
// model.
var AgentDecisionTooLarge = frame("DECISION_TOO_LARGE")
