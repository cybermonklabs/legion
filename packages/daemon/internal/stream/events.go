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

type TurnStart struct {
	Claim claim.Token
}

type TurnEnd struct {
	Claim    claim.Token
	Terminal bool
}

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
