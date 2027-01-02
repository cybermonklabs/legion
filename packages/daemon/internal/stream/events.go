package stream

import (
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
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
	TurnEnds     bool
	Permit       *runtime.HelloPermit `json:"-"`
}

type TurnStart struct {
	Permit     *runtime.HelloPermit `json:"-"`
	Claim      claim.Token
	DeliveryID string
}

type TurnEnd struct {
	Permit     *runtime.HelloPermit `json:"-"`
	Claim      claim.Token
	Number     uint64
	Generation uint64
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

type PromptResult struct {
	Claim        claim.Token
	DeliveryID   string
	SendID       string
	AgentInvoked bool
	Status       string
	Error        string
	Retryable    bool
	HTTPStatus   int
	Provider     string
	Model        string
	Code         string
	Outcome      runtime.Outcome
	TurnSequence uint64
	Generation   uint64
}

type LateRefusal struct {
	Claim        claim.Token
	DeliveryID   string
	SendID       string
	Error        string
	Outcome      runtime.Outcome
	Replayed     bool
	Unanswered   bool
	ConnSequence uint64
}

type Answered struct {
	Claim           claim.Token
	Provider, Model string
	Generation      uint64
	ConnSequence    uint64
}

type FinalTotals struct {
	Claim       claim.Token
	Generation  uint64
	Totals      shimwire.Totals
	StableSince time.Time
	ObservedAt  time.Time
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
func (ToolStep) isEvent()     {}
func (PromptResult) isEvent() {}
func (LateRefusal) isEvent()  {}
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
