package gateway

import (
	"slices"
	"sync"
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

func (c *conn) awaitEarlierAnswers(a *answer, inputs []int64) {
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
	for _, b := range earlier {
		select {
		case <-b.appended:
		case <-c.ctx.Done():
			return
		}
		if !slices.Contains(inputs, b.seq) {
			continue
		}
		select {
		case <-b.sent:
		case <-c.ctx.Done():
			return
		}
	}
}
