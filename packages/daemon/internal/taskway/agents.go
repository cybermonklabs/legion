package taskway

import (
	"sync"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// AgentState is what a pod's launcher says about the agent of one run: the login it made for it, the
// conversation once it is open, and the turn that runs now. The launcher sends it at each new
// connection and at each change, so the same state comes more than once.
type AgentState struct {
	Generation   uint64
	PodUID       string
	Session      string
	Conversation string
	Turn         string
	Thumbprint   string
	PodToken     string
}

func (s AgentState) login() bool { return s.Thumbprint != "" && s.PodToken != "" }

// Agents turns those states into the events the claim's machine takes, the same ones a shim's own
// connection makes: the agent's login, and the start and the end of each turn. It tells each change
// once, because a launcher repeats a state that nothing changed.
type Agents struct {
	mu   sync.Mutex
	seen map[claim.Token]AgentState
}

func NewAgents() *Agents { return &Agents{seen: map[claim.Token]AgentState{}} }

// Took reads the state against the one before it and gives the events that follow from the change.
// A state of a run older than the one it last took tells nothing: a late connection of a launcher
// that the daemon has replaced must not move the claim.
func (a *Agents) Took(token claim.Token, state AgentState) []supervise.Event {
	a.mu.Lock()
	defer a.mu.Unlock()
	held, taken := a.seen[token]
	if taken && held.Generation > state.Generation {
		return nil
	}
	var events []supervise.Event
	newRun := !taken || held.Generation != state.Generation
	if state.login() && (newRun || held.Thumbprint != state.Thumbprint || held.PodToken != state.PodToken) {
		events = append(events, supervise.StreamHello{Claim: token, Generation: state.Generation,
			AgentSecrets: &supervise.AgentSecretsIdentity{Thumbprint: state.Thumbprint, PodToken: state.PodToken}})
	}
	switch {
	case newRun:
		// The run before it is gone with its pod, and its death ends the claim's turn. An end here
		// would say that the agent of the new run finished a turn it never ran.
	case held.Turn == state.Turn:
	case state.Turn != "":
		events = append(events, supervise.StreamTurnStart{Claim: token})
	default:
		events = append(events, supervise.StreamTurnEnd{Claim: token, Generation: held.Generation})
	}
	a.seen[token] = state
	return events
}

// Forget drops what the daemon knows of a claim's agent, so that the next state of it tells
// everything again. The daemon forgets a claim that left this way or ended.
func (a *Agents) Forget(token claim.Token) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.seen, token)
}
