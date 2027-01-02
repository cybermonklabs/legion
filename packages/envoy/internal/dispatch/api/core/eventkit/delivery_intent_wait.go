package eventkit

import (
	"sync"
)

type SettleNotices struct {
	mu      sync.Mutex
	next    uint64
	Waiting map[string]map[uint64]chan struct{} `json:"-" dispatch:"private"`
}

func (n *SettleNotices) WaitFor(intents []string) (<-chan struct{}, func()) {
	signal := make(chan struct{}, 1)
	n.mu.Lock()
	defer n.mu.Unlock()
	id := n.next
	n.next++
	for _, intent := range intents {
		waiters := n.Waiting[intent]
		if waiters == nil {
			waiters = map[uint64]chan struct{}{}
			n.Waiting[intent] = waiters
		}
		waiters[id] = signal
	}
	return signal, func() {
		n.mu.Lock()
		defer n.mu.Unlock()
		for _, intent := range intents {
			delete(n.Waiting[intent], id)
			if len(n.Waiting[intent]) == 0 {
				delete(n.Waiting, intent)
			}
		}
	}
}

func (n *SettleNotices) Settled(intentID string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, waiter := range n.Waiting[intentID] {
		Signal(waiter)
	}
}

func (n *SettleNotices) Connected() {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, waiters := range n.Waiting {
		for _, waiter := range waiters {
			Signal(waiter)
		}
	}
}

type DeliveryWrite struct {
	PostKind  string
	PostID    string
	IntentIDs []string
}
