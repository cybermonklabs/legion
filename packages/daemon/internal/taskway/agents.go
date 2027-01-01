package taskway

import (
	"sync"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// AgentState is what a pod's launcher says about the agent of one run: the connection it says it on,
// the login it made for the agent, the conversation once it is open, and the turn that runs now.
// Compacting says that this turn is a compaction of the conversation.
// WantsTask says that the agent's last question for a task that went to the daemon got no may-start. The
// launcher says all this at each new connection and at each change, so the same state comes more than once.
type AgentState struct {
	Connection   uint64
	Generation   uint64
	Session      string
	Conversation string
	Turn         string
	WantsTask    bool
	Compacting   bool // control
	Thumbprint   string
	PodToken     string
}

func (s AgentState) login() *supervise.AgentSecretsIdentity {
	if s.Thumbprint == "" && s.PodToken == "" {
		return nil
	}
	return &supervise.AgentSecretsIdentity{Thumbprint: s.Thumbprint, PodToken: s.PodToken}
}

// Agents turns those states into the events a claim's machine takes, the same ones a shim makes on
// its own connection: the hello of each connection, with the login where the run has one, and the
// start and the end of each turn. It tells a change once, because a launcher says again a state that
// nothing changed.
//
// The daemon numbers no end here: the ends the launcher counts are the ones it sends itself, and an
// end without a number is the one of the claim's own run.
type Agents struct {
	mu   sync.Mutex
	seen map[claim.Token]AgentState
}

func NewAgents() *Agents { return &Agents{seen: map[claim.Token]AgentState{}} }

// State gives the last state of a claim's agent, or false until its launcher has said one to this daemon.
func (a *Agents) State(token claim.Token) (AgentState, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	state, told := a.seen[token]
	return state, told
}

// Took reads a state against the one before it and gives the events that follow. A state of a run or
// a connection older than the last one tells nothing: a line read late from a launcher the daemon has
// replaced must move no claim.
func (a *Agents) Took(token claim.Token, state AgentState) []supervise.Event {
	a.mu.Lock()
	defer a.mu.Unlock()
	held, taken := a.seen[token]
	if taken && (held.Generation > state.Generation ||
		(held.Generation == state.Generation && held.Connection > state.Connection)) {
		return nil
	}
	newRun := !taken || held.Generation != state.Generation
	var events []supervise.Event
	if newRun || held.Connection != state.Connection || held.Thumbprint != state.Thumbprint || held.PodToken != state.PodToken {
		events = append(events, supervise.StreamHello{Claim: token, Generation: state.Generation, AgentSecrets: state.login()})
	}
	// A run that ends takes its turn with it, and the death of its process ends the claim's turn. An
	// end here would say that the agent of the new run finished a turn it never ran.
	if !newRun && held.Turn != state.Turn {
		if held.Turn != "" {
			events = append(events, supervise.StreamTurnEnd{Claim: token, Generation: state.Generation})
		}
		if state.Turn != "" {
			events = append(events, supervise.StreamTurnStart{Claim: token})
		}
	}
	if newRun && state.Turn != "" {
		events = append(events, supervise.StreamTurnStart{Claim: token})
	}
	a.seen[token] = state
	return events
}

// WantsTask says whether the agent of a claim waits for the message that a task is there. It is false
// until the launcher has said its state to this daemon.
func (a *Agents) WantsTask(token claim.Token) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.seen[token].WantsTask
}

// Forget drops what the daemon holds of a claim's agent, so that its next state tells everything
// again. The daemon forgets a claim that left this way or ended.
func (a *Agents) Forget(token claim.Token) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.seen, token)
}
