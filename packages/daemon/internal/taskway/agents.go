package taskway

import (
	"sync"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// AgentState is what a pod's launcher says about the agent of one run: the connection it says it on,
// the login it made for the agent, the conversation once it is open, and the turn that runs now.
// Compacting says that this turn is a compaction of the conversation, Unasked that it has not asked the model yet, and
// Stopped that somebody stopped it.
// The launcher says all this at each new connection and at each change, so the same state comes more than once.
// EndsUnsent says that the launcher holds the end of a turn that the daemon has not confirmed; a
// daemon that restarted learns of that end from it.
type AgentState struct {
	Connection   uint64
	Generation   uint64
	Session      string
	Conversation string
	Turn         string
	EndsUnsent   bool
	Compacting   bool
	Unasked      bool
	Stopped      bool
	OwesTurn     *bool
	LastUnasked  string
	Thumbprint   string
	PodToken     string
}

func (s AgentState) login() *supervise.AgentSecretsIdentity {
	if s.Thumbprint == "" && s.PodToken == "" {
		return nil
	}
	return &supervise.AgentSecretsIdentity{Thumbprint: s.Thumbprint, PodToken: s.PodToken}
}

func (s AgentState) turnStart(token claim.Token, again bool) supervise.Event {
	return supervise.StreamTurnStart{Claim: token, Generation: s.Generation, Again: again, NoWork: s.Compacting || s.Unasked, Stopped: s.Stopped, Turn: s.Turn}
}

// Agents turns those states into the events a claim's machine takes, the same ones a shim makes on
// its own connection: the hello of each connection, with the login where the run has one, and the
// start and the end of each turn. It tells a change once, because a launcher says again a state that
// nothing changed. The start of a turn says when the turn is no work of the agent, or none yet.
//
// The registration of the open conversation and its ready come with every state, between the hello and
// the turns. The claim's machine takes each once, so a registration that failed is tried again with the
// launcher's next state, and a daemon that restarted keeps nothing for it. A turn that an earlier state
// told is told again while it runs, since a claim that was not ready then did not take its start.
//
// The daemon numbers no end here: the ends the launcher counts are the ones it sends itself, and an
// end without a number is the one of the claim's own run.
type Agents struct {
	mu   sync.Mutex
	seen map[claim.Token]AgentState
	ends map[claim.Token]turnEnds
}

// turnEnds are the turns of one run whose end the launcher has not sent. Its state says at once that a
// turn is over, but it sends the turn's end only after Dispatch answered each report that the turn
// saved, so the state and the end come in either order. owed says of each turn whether the launcher's last
// state with it said that it had asked the model nothing.
type turnEnds struct {
	generation uint64
	owed       map[string]bool
	early      map[string]bool
}

func NewAgents() *Agents {
	return &Agents{seen: map[claim.Token]AgentState{}, ends: map[claim.Token]turnEnds{}}
}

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
	if state.Session != "" {
		events = append(events, supervise.RequestRegister{Claim: token, Generation: state.Generation, Session: state.Session, Launcher: true})
	}
	open := state.Session != "" && state.Conversation != ""
	if open {
		events = append(events, supervise.RequestReady{Claim: token, Generation: state.Generation, Session: state.Session, Launcher: true})
	}
	// A run that ends takes its turn with it, and the death of its process ends the claim's turn. An
	// end here would say that the agent of the new run finished a turn it never ran.
	if !newRun && held.Turn != "" && held.Turn != state.Turn {
		events = append(events, supervise.StreamTurnEnd{Claim: token, Generation: state.Generation})
		a.owe(token, state.Generation, held.Turn, held.Unasked)
	}
	if again := !newRun && held.Turn == state.Turn; state.Turn != "" && (open || !again) {
		events = append(events, state.turnStart(token, again))
	}
	if state.OwesTurn != nil {
		events = append(events, supervise.StreamTurnOwed{Claim: token, Generation: state.Generation, Owes: *state.OwesTurn})
	}
	if ends, held := a.ends[token]; newRun && held && ends.generation != state.Generation {
		delete(a.ends, token)
	}
	a.seen[token] = state
	return events
}

func (a *Agents) owe(token claim.Token, generation uint64, turn string, unasked bool) {
	ends := a.endsOf(token, generation)
	if ends.early[turn] {
		delete(ends.early, turn)
		return
	}
	ends.owed[turn] = unasked
}

func (a *Agents) endsOf(token claim.Token, generation uint64) turnEnds {
	ends, held := a.ends[token]
	if !held || ends.generation != generation {
		ends = turnEnds{generation: generation, owed: map[string]bool{}, early: map[string]bool{}}
		a.ends[token] = ends
	}
	return ends
}

// Ended takes the end of a turn that the launcher sent. It says whether the launcher's last state with this turn said that
// the turn had asked the model nothing. An end that comes again, also at the same time as the first one, says it no second time.
func (a *Agents) Ended(token claim.Token, generation uint64, turn string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	seen, taken := a.seen[token]
	if taken && seen.Generation > generation {
		return false
	}
	if held, taken := a.ends[token]; taken && held.generation > generation {
		return false
	}
	ends := a.endsOf(token, generation)
	if unasked, owed := ends.owed[turn]; owed {
		delete(ends.owed, turn)
		return unasked
	}
	again := ends.early[turn]
	ends.early[turn] = true
	return !again && seen.Generation == generation && seen.Turn == turn && seen.Unasked
}

// OwesTurnEnd says whether the run of that generation has ended a turn whose end the launcher has
// not sent yet, because a report that the turn saved has no answer from Dispatch, or whether the
// launcher's last state says that it holds the end of a turn that this daemon has not confirmed.
func (a *Agents) OwesTurnEnd(token claim.Token, generation uint64) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if seen, taken := a.seen[token]; taken && seen.Generation == generation && seen.EndsUnsent {
		return true
	}
	ends, held := a.ends[token]
	return held && ends.generation == generation && len(ends.owed) > 0
}

// StateTold says whether the launcher has said the state of the run of that generation to this daemon
// since its start. Until it has, this daemon cannot know whether a turn of the run is open.
func (a *Agents) StateTold(token claim.Token, generation uint64) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	seen, taken := a.seen[token]
	return taken && seen.Generation == generation
}

// Forget drops what the daemon holds of a claim's agent, so that its next state tells everything
// again. The daemon forgets a claim that left this way or ended.
func (a *Agents) Forget(token claim.Token) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.seen, token)
	delete(a.ends, token)
}
