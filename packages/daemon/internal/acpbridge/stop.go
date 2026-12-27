package acpbridge

import (
	"context"
	"time"
)

// turnStopTimeout is how long a stop waits for the turn to end before it is answered not_taken.
const turnStopTimeout = 3 * time.Second

type stopRequest struct {
	id, turn string
	answer   chan<- InboxAnswer
}

// turnStop is the stop of the running turn. Every request for the same turn gets its answer.
type turnStop struct {
	requests []stopRequest
	queued   int // how many messages waited when the stop came
	bound    <-chan time.Time
}

// requestStop stops the turn that the request names, and no later one.
func (b *bridge) requestStop(req stopRequest) {
	switch {
	case b.turn == "" || req.turn != b.turn:
		b.log.Printf("stop %s of turn %s: that turn does not run", req.id, req.turn)
		req.answer <- InboxAnswer{ID: req.id, OK: true, Outcome: "nothing"}
	case b.pendingStop != nil:
		b.pendingStop.requests = append(b.pendingStop.requests, req)
	default:
		b.log.Printf("stop %s of turn %s", req.id, req.turn)
		b.pendingStop = &turnStop{requests: []stopRequest{req}, queued: len(b.queue), bound: b.cfg.clock().After(turnStopTimeout)}
		session := b.session
		go func() {
			ctx, cancel := context.WithTimeout(b.ctx, turnStopTimeout)
			defer cancel()
			if err := session.Cancel(ctx); err != nil {
				b.mail.put(func() { b.log.Printf("the turn could not be cancelled: %v", err) })
			}
		}()
	}
}

func (b *bridge) stopBound() <-chan time.Time {
	if b.pendingStop == nil {
		return nil
	}
	return b.pendingStop.bound
}

func (b *bridge) answerStop(outcome string, withdrawn []string, err error) {
	p := b.pendingStop
	if p == nil {
		return
	}
	b.pendingStop = nil
	answer := InboxAnswer{OK: err == nil, Outcome: outcome}
	if err != nil {
		answer.Error = err.Error()
	}
	if outcome == "stopped" {
		if withdrawn == nil {
			withdrawn = []string{}
		}
		answer.Withdrawn = &withdrawn
	}
	for _, req := range p.requests {
		b.log.Printf("stop %s of turn %s: %s %s, withdrew %v", req.id, req.turn, outcome, answer.Error, withdrawn)
		answer.ID = req.id
		req.answer <- answer
	}
}

func (b *bridge) addWatch(w *turnWatch) {
	if b.watches == nil {
		b.watches = map[*turnWatch]struct{}{}
	}
	b.watches[w] = struct{}{}
	w.updates <- b.turn
}

func (b *bridge) removeWatch(w *turnWatch) { delete(b.watches, w) }

// publishTurn tells each watcher which turn runs. One that stopped reading is let go.
func (b *bridge) publishTurn() {
	for w := range b.watches {
		select {
		case w.updates <- b.turn:
		default:
			delete(b.watches, w)
			close(w.dropped)
		}
	}
}
