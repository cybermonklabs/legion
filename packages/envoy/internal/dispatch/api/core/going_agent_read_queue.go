package core

import (
	"context"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const agentReadPlaces = 2

type AgentReadQueue struct {
	mu      sync.Mutex
	serving int
	waiting []chan struct{}
}

func (q *AgentReadQueue) Take(ctx context.Context) (func(), bool) {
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

func noteRunReader(ctx context.Context, person model.Actor) {
	if person.Credential != nil && person.Credential.TokenID != "" {
		accesslog.NoteToken(ctx, accesslog.KindToken, person.ID, person.Credential.TokenID)
		return
	}
	accesslog.Note(ctx, accesslog.KindUser, person.ID)
}
