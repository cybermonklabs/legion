package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

type pendingPrompt struct {
	done     chan struct{}
	answered chan struct{}
	id       string
}

type receiptMark struct {
	seq int64
	err error
}

type promptRef struct {
	sid     string
	arrival int64
}

const arrivalKey = "dev.theorem.legion.gateway/arrival"

const promptCommitWait = 10 * time.Second

func (c *conn) arrive(method, sid, id string) int64 {
	c.mu.Lock()
	c.arrivals++
	arrival := c.arrivals
	isInput := method == acp.AgentMethodSessionPrompt || method == legionacp.MethodSubmit || method == legionacp.MethodSteering
	isStop := method == acp.AgentMethodSessionClose || method == legionacp.MethodStop
	if method == acp.AgentMethodSessionPrompt {
		p := &pendingPrompt{done: make(chan struct{}), answered: make(chan struct{}), id: id}
		if c.uncommitted[sid] == nil {
			c.uncommitted[sid] = map[int64]*pendingPrompt{}
		}
		if c.unanswered[sid] == nil {
			c.unanswered[sid] = map[int64]*pendingPrompt{}
		}
		c.uncommitted[sid][arrival] = p
		c.unanswered[sid][arrival] = p
		if id != "" {
			c.promptIDs[id] = promptRef{sid: sid, arrival: arrival}
		}
	}
	if isStop {
		if c.stops[sid] == nil {
			c.stops[sid] = map[int64]chan struct{}{}
		}
		c.stops[sid][arrival] = make(chan struct{})
		if id != "" {
			c.stopIDs[id] = promptRef{sid: sid, arrival: arrival}
		}
	}
	var barriers []chan struct{}
	if isInput {
		for a, done := range c.stops[sid] {
			if a < arrival {
				barriers = append(barriers, done)
			}
		}
		if id != "" {
			c.markIDs[id] = arrival
		}
	}
	c.mu.Unlock()
	if !isInput {
		return arrival
	}
	for _, done := range barriers {
		select {
		case <-done:
		case <-c.ctx.Done():
			c.mu.Lock()
			c.marks[arrival] = receiptMark{err: c.ctx.Err()}
			c.mu.Unlock()
			return arrival
		}
	}
	session, err := uuid.Parse(sid)
	var head sessionlog.Head
	if err == nil {
		head, err = c.g.log.Head(c.ctx, session)
	}
	c.mu.Lock()
	c.marks[arrival] = receiptMark{seq: head.HeadSeq, err: err}
	c.mu.Unlock()
	return arrival
}

func (c *conn) receipt(arrival int64) (int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	mark, ok := c.marks[arrival]
	if !ok {
		return 0, errors.New("gateway: missing input receipt mark")
	}
	delete(c.marks, arrival)
	return mark.seq, mark.err
}

func (c *conn) stopSettledLocked(sid string, arrival int64) {
	if done, ok := c.stops[sid][arrival]; ok {
		close(done)
		delete(c.stops[sid], arrival)
		if len(c.stops[sid]) == 0 {
			delete(c.stops, sid)
		}
	}
}

func (c *conn) stopSettled(sid string, arrival int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stopSettledLocked(sid, arrival)
}

func (c *conn) committed(sid string, arrival int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.clearLocked(sid, arrival)
}

func (c *conn) responded(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ref, ok := c.promptIDs[id]; ok {
		c.clearLocked(ref.sid, ref.arrival)
		if p := c.unanswered[ref.sid][ref.arrival]; p != nil {
			close(p.answered)
			delete(c.unanswered[ref.sid], ref.arrival)
			if len(c.unanswered[ref.sid]) == 0 {
				delete(c.unanswered, ref.sid)
			}
		}
		delete(c.promptIDs, id)
	}
	if ref, ok := c.stopIDs[id]; ok {
		c.stopSettledLocked(ref.sid, ref.arrival)
		delete(c.stopIDs, id)
	}
	if arrival, ok := c.markIDs[id]; ok {
		delete(c.marks, arrival)
		delete(c.markIDs, id)
	}
}

func (c *conn) pendingPrompts() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.promptIDs) > 0 || len(c.stopIDs) > 0 || len(c.markIDs) > 0
}

func (c *conn) clearLocked(sid string, arrival int64) {
	p, ok := c.uncommitted[sid][arrival]
	if !ok {
		return
	}
	close(p.done)
	delete(c.uncommitted[sid], arrival)
	if len(c.uncommitted[sid]) == 0 {
		delete(c.uncommitted, sid)
	}
}

func (c *conn) awaitPrompts(ctx context.Context, sid string, arrival int64) {
	c.mu.Lock()
	var earlier []chan struct{}
	for a, p := range c.uncommitted[sid] {
		if a < arrival {
			earlier = append(earlier, p.done)
		}
	}
	c.mu.Unlock()
	if len(earlier) == 0 {
		return
	}
	timeout := time.NewTimer(promptCommitWait)
	defer timeout.Stop()
	for _, done := range earlier {
		select {
		case <-done:
		case <-timeout.C:
			c.g.opts.Logger.Warn("gateway: a cancel stopped waiting for an earlier prompt's input", "session", sid)
			return
		case <-ctx.Done():
			return
		}
	}
}

func (c *conn) awaitPromptAnswers(ctx context.Context, sid string, arrival int64) error {
	c.mu.Lock()
	var earlier []chan struct{}
	for a, p := range c.unanswered[sid] {
		if a < arrival {
			earlier = append(earlier, p.answered)
		}
	}
	c.mu.Unlock()
	for _, done := range earlier {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		case <-c.ctx.Done():
			return c.ctx.Err()
		}
	}
	return nil
}

func arrivalOf(meta acp.Meta) int64 {
	var arrival int64
	if raw, ok := meta[arrivalKey]; ok {
		_ = json.Unmarshal(raw, &arrival)
	}
	return arrival
}
