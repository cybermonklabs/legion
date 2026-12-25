package stream

import (
	"sync"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

type Event interface{ isEvent() }

type AgentSecretsIdentity struct {
	Thumbprint, PodToken string
}

type Hello struct {
	Claim        claim.Token
	Generation   uint64
	AgentSecrets *AgentSecretsIdentity
}

// TurnStart is OMP's agent_start. It names no task: which task a turn reads is the card the agent
// writes in it (CardTaken), and placing the two is the supervisor's rule.
type TurnStart struct {
	Claim claim.Token
}

// TurnEnd is OMP's agent_end: a run of the agent is over. Terminal is whether it is the last run
// of its turn (shimwire.AgentEnd.Terminal): a run that is not is followed at once by the next
// run, which reads a message or an Envoy card the ended run took too late to read itself.
type TurnEnd struct {
	Claim    claim.Token
	Terminal bool
}

// CardTaken is the agent writing an Envoy card into its session: the message_end of a custom
// message of pi-envoy's (customType envoy-message), or the one the Claude Code bridge writes in
// its place when Claude Code takes the card. EventID is the event id of the Envoy message the
// card shows (message.details.event_id), which the daemon's publish of a task was answered with,
// so it names the task the agent took. A card is written in the place the agent reads it: inside
// the run that reads it, or folded in between runs ahead of the run that reads it. It is the
// moment pi-envoy answers the card done, so a card the shim's backlog held while no daemon was
// connected reaches the next connection in the same order.
type CardTaken struct {
	Claim   claim.Token
	EventID string
}

type LegacyPrompt struct {
	Claim        claim.Token
	Generation   uint64
	ConnSequence uint64
	Delivery     string
	Send         string
	Worked       bool
}

type TaskIdle struct {
	Claim        claim.Token
	Generation   uint64
	ConnSequence uint64
	Delivery     string
	Key          string
}

type ToolStep struct {
	Claim        claim.Token
	Tool         string
	CallID       string
	ArgsBytes    int
	ArgsHash     string
	End          bool
	ConnSequence uint64
}

type Answered struct {
	Claim           claim.Token
	Provider, Model string
	StopReason      string
	Generation      uint64
}

type FinalTotals struct {
	Claim      claim.Token
	Generation uint64
	Totals     shimwire.Totals
}

type Closed struct {
	Claim claim.Token
}

type Drained struct {
	Claim claim.Token
	Done  chan<- struct{}
}

type Passed struct {
	Done chan<- struct{}
}

func (Hello) isEvent()        {}
func (TurnStart) isEvent()    {}
func (TurnEnd) isEvent()      {}
func (CardTaken) isEvent()    {}
func (LegacyPrompt) isEvent() {}
func (TaskIdle) isEvent()     {}
func (ToolStep) isEvent()     {}
func (Answered) isEvent()     {}
func (FinalTotals) isEvent()  {}
func (Closed) isEvent()       {}
func (Drained) isEvent()      {}
func (Passed) isEvent()       {}

type eventQueue struct {
	mu     sync.Mutex
	items  []Event
	wake   chan struct{}
	closed bool
	out    chan Event
}

func newEventQueue() *eventQueue {
	q := &eventQueue{wake: make(chan struct{}, 1), out: make(chan Event)}
	go q.forward()
	return q
}

func (q *eventQueue) push(event Event) {
	q.mu.Lock()
	q.items = append(q.items, event)
	q.mu.Unlock()
	q.signal()
}

func (q *eventQueue) close() {
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()
	q.signal()
}

func (q *eventQueue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *eventQueue) forward() {
	defer close(q.out)
	for range q.wake {
		q.mu.Lock()
		items, closed := q.items, q.closed
		q.items = nil
		q.mu.Unlock()
		for _, event := range items {
			q.out <- event
		}
		if closed {
			return
		}
	}
}
