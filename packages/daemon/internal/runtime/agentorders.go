package runtime

import "errors"

// The ends of an order of the controller to an agent whose program the launcher runs, beside the
// launcher's own refusal, a *shimwire.LauncherOrderError.
var (
	// ErrAgentNotOpen says that no launcher has a conversation of this agent open. Nothing was sent.
	ErrAgentNotOpen = errors.New("the agent has no open conversation")
	// ErrOrderNotTaken says that the agent's launcher does not take this order. Nothing was sent.
	ErrOrderNotTaken = errors.New("the launcher of this agent does not take that order")
	// ErrOrderUnanswered says that the order was sent and no answer came, so the agent can have
	// followed it.
	ErrOrderUnanswered = errors.New("the launcher did not answer the order")
)
