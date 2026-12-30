package core

import (
	"context"
	"slices"
	"sync"
)

// agentReadPlaces is how many of the agent's reads the server serves at once, for every run
// together (agentReadQueue): each read runs its route's statements, so the runs together hold at
// most this many of the database's backends, and the reads of a person beside them keep theirs.
const agentReadPlaces = 2

// agentReadQueue serves at most agentReadPlaces of the agent's reads at once; the others wait in
// the order they came. Its zero value serves.
type AgentReadQueue struct {
	mu      sync.Mutex
	serving int
	waiting []chan struct{}
}

// take waits for a place, in the order the reads came, and answers the function that gives it
// back; it answers false, holding no place, where ctx ended first.
func (q *AgentReadQueue) take(ctx context.Context) (func(), bool) {
	q.mu.Lock()
	if q.serving < agentReadPlaces {
		q.serving++
		q.mu.Unlock()
		return q.give, true
	}
	turn := make(chan struct{})
	q.waiting = append(q.waiting, turn)
	q.mu.Unlock()
	select {
	case <-turn:
		return q.give, true
	case <-ctx.Done():
	}
	q.mu.Lock()
	at := slices.Index(q.waiting, turn)
	if at >= 0 {
		q.waiting = slices.Delete(q.waiting, at, at+1)
	}
	q.mu.Unlock()
	if at < 0 {
		q.give()
	}
	return nil, false
}

func (q *AgentReadQueue) give() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.waiting) == 0 {
		q.serving--
		return
	}
	close(q.waiting[0])
	q.waiting = slices.Delete(q.waiting, 0, 1)
}
