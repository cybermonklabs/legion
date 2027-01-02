package relay

import (
	"sync"

	"github.com/sjawhar/envoy/agenthost/abi"
)

type frameQueue struct {
	mu     sync.Mutex
	items  []abi.Frame
	closed bool
	wake   chan struct{}
	out    chan abi.Frame
}

func newFrameQueue() *frameQueue {
	q := &frameQueue{wake: make(chan struct{}, 1), out: make(chan abi.Frame)}
	go q.pump()
	return q
}

func (q *frameQueue) push(f abi.Frame) {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return
	}
	q.items = append(q.items, f)
	q.mu.Unlock()
	q.signal()
}

func (q *frameQueue) close() {
	q.mu.Lock()
	q.closed = true
	q.items = nil
	q.mu.Unlock()
	q.signal()
}

func (q *frameQueue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *frameQueue) pump() {
	defer close(q.out)
	for {
		q.mu.Lock()
		if q.closed {
			q.mu.Unlock()
			return
		}
		if len(q.items) == 0 {
			q.mu.Unlock()
			<-q.wake
			continue
		}
		next := q.items[0]
		q.mu.Unlock()
		select {
		case q.out <- next:
			q.mu.Lock()
			if len(q.items) > 0 {
				q.items[0] = abi.Frame{}
				q.items = q.items[1:]
			}
			q.mu.Unlock()
		case <-q.wake:
		}
	}
}
