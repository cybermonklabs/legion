package gateway

import (
	"context"
	"slices"
	"sync"
	"time"
)

type answer struct {
	sid      string
	arrival  int64
	id       string
	seq      int64
	once     sync.Once
	appended chan struct{}
	sent     chan struct{}
}

func (c *conn) openAnswer(sid string, arrival int64) *answer {
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.uncommitted[sid][arrival]
	if p == nil || p.id == "" {
		return nil
	}
	if _, taken := c.answers[p.id]; taken {
		return nil
	}
	a := &answer{sid: sid, arrival: arrival, id: p.id, appended: make(chan struct{}), sent: make(chan struct{})}
	c.answers[p.id] = a
	return a
}

func (a *answer) commit(seq int64) {
	if a == nil {
		return
	}
	a.once.Do(func() {
		a.seq = seq
		close(a.appended)
	})
}

func (c *conn) answerSent(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if a, ok := c.answers[id]; ok {
		delete(c.answers, id)
		close(a.sent)
	}
}

// awaitEarlierAnswers holds this prompt's answer until the connection has written the answer of
// every prompt of the session that arrived before it and shares the turn that took this one. It
// waits for a prompt that has not committed yet only as long as promptCommitWait, because a
// prompt the turn did not take never reaches its answer.
func (c *conn) awaitEarlierAnswers(ctx context.Context, a *answer, inputs []int64) {
	if a == nil {
		return
	}
	c.mu.Lock()
	var earlier []*answer
	for _, b := range c.answers {
		if b.sid == a.sid && b.arrival < a.arrival {
			earlier = append(earlier, b)
		}
	}
	c.mu.Unlock()
	slices.SortFunc(earlier, func(x, y *answer) int { return int(x.arrival - y.arrival) })
	for _, b := range earlier {
		if !c.sharesTurn(ctx, b, inputs) {
			continue
		}
		select {
		case <-b.sent:
		case <-ctx.Done():
			return
		case <-c.ctx.Done():
			return
		}
	}
}

func (c *conn) sharesTurn(ctx context.Context, b *answer, inputs []int64) bool {
	select {
	case <-b.appended:
		return slices.Contains(inputs, b.seq)
	default:
	}
	timeout := time.NewTimer(promptCommitWait)
	defer timeout.Stop()
	select {
	case <-b.appended:
		return slices.Contains(inputs, b.seq)
	case <-timeout.C:
	case <-ctx.Done():
	case <-c.ctx.Done():
	}
	return false
}

// afterAnswer runs fn once the connection has written the answer of the request id names. An
// answer the connection never writes runs nothing: the connection is closing.
func (c *conn) afterAnswer(id string, fn func()) {
	if id == "" {
		fn()
		return
	}
	c.mu.Lock()
	c.pending[id] = append(c.pending[id], fn)
	c.mu.Unlock()
}

func (c *conn) answered(id string) {
	c.mu.Lock()
	fns := c.pending[id]
	delete(c.pending, id)
	c.mu.Unlock()
	for _, fn := range fns {
		fn()
	}
}
