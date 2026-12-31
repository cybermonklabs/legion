package gateway

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/event"
	"github.com/cybermonklabs/legion/packages/envoy/legionacp"
)

const pageSize = 256

const liveBuffer = 1024

type live struct {
	turn, step int
	thought    bool
	text       string
	failed     bool
	waitUntil  *time.Time
}

type stream struct {
	c   *conn
	sid uuid.UUID

	kick  chan struct{}
	lives chan live
	held  []live

	mu       sync.Mutex
	next     int64
	waiters  map[int64][]*waiter
	streamed map[step]bool
	dropped  map[step]bool
}

type step struct{ turn, step int }

func newStream(c *conn, sid uuid.UUID, next int64) *stream {
	s := &stream{
		c:        c,
		sid:      sid,
		kick:     make(chan struct{}, 1),
		lives:    make(chan live, liveBuffer),
		next:     next,
		waiters:  map[int64][]*waiter{},
		streamed: map[step]bool{},
		dropped:  map[step]bool{},
	}
	s.kickNow()
	return s
}

func (s *stream) kickNow() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

func (s *stream) offerLive(l live) {
	select {
	case s.lives <- l:
	default:
		s.mu.Lock()
		s.dropped[step{l.turn, l.step}] = true
		s.mu.Unlock()
	}
}

func (s *stream) pump() {
	ctx := s.c.ctx
	for {
		select {
		case <-ctx.Done():
			return
		case l := <-s.lives:
			s.sendLive(ctx, l)
		case <-s.kick:
			if err := s.drain(ctx); err != nil && ctx.Err() == nil {
				s.c.g.opts.Logger.Error("gateway: stream a session", "session", s.sid, "error", err)
			}
		}
	}
}

func (s *stream) drain(ctx context.Context) error {
	defer s.flushHeld(ctx)
	s.mu.Lock()
	next := s.next
	s.mu.Unlock()
	for {
		evs, err := s.c.g.log.Range(ctx, s.sid, next, next+pageSize-1)
		if err != nil {
			return fmt.Errorf("read from seq %d: %w", next, err)
		}
		for _, ev := range evs {
			if ev.Kind == event.KindModelReply {
				if reply, err := event.Decode[event.ModelReply](ev.Body); err == nil {
					s.drainLive(ctx, step{reply.Turn, reply.Step})
				}
			}
			s.send(ctx, ev)
			next = ev.Seq + 1
		}
		if len(evs) < pageSize {
			return nil
		}
	}
}

func (s *stream) drainLive(ctx context.Context, reply step) {
	later := func(l live) bool { return l.turn > reply.turn || l.turn == reply.turn && l.step > reply.step }
	keep := s.held[:0]
	for _, l := range s.held {
		if later(l) {
			keep = append(keep, l)
		} else {
			s.sendLive(ctx, l)
		}
	}
	s.held = keep
	for {
		select {
		case l := <-s.lives:
			if later(l) {
				s.held = append(s.held, l)
			} else {
				s.sendLive(ctx, l)
			}
		default:
			return
		}
	}
}

func (s *stream) flushHeld(ctx context.Context) {
	for _, l := range s.held {
		s.sendLive(ctx, l)
	}
	s.held = nil
}

func (s *stream) sendLive(ctx context.Context, l live) {
	key := step{l.turn, l.step}
	s.mu.Lock()
	switch {
	case l.failed:
		delete(s.streamed, key)
	case l.waitUntil == nil:
		s.streamed[key] = true
	}
	meta := updateMeta{delta: &legionacp.Delta{After: s.next - 1, Turn: l.turn, Step: l.step, Failed: l.failed, WaitUntil: l.waitUntil}}
	s.mu.Unlock()
	update := acp.UpdateAgentMessageText(l.text)
	switch {
	case l.failed:
		update = acp.UpdateAgentMessageText(attemptFailedText(l.text))
	case l.waitUntil != nil:
		update = acp.UpdateAgentMessageText(waitText(*l.waitUntil, l.text))
	case l.thought:
		update = acp.UpdateAgentThoughtText(l.text)
	}
	s.notify(ctx, update, meta)
}

func attemptFailedText(why string) string {
	if why == "" {
		return "\n[This model's reply stopped part way; the next model answers.]\n"
	}
	return "\n[This model's reply stopped part way (" + why + "); the next model answers.]\n"
}

func waitText(until time.Time, why string) string {
	text := "\n[Waiting until " + until.UTC().Format(time.RFC3339)
	if why != "" {
		text += ": " + why
	}
	return text + ".]\n"
}

func (s *stream) send(ctx context.Context, ev event.Event) {
	switch ev.Kind {
	case event.KindInput:
		in, err := event.Decode[event.Input](ev.Body)
		if err == nil && !s.c.isMine(in.DeliveryID) {
			meta := updateMeta{seq: ev.Seq, source: string(in.Source), deliveryID: in.DeliveryID}
			for _, u := range inputUpdates(in.Items) {
				s.notify(ctx, u, meta)
			}
		}
	case event.KindModelReply:
		reply, err := event.Decode[event.ModelReply](ev.Body)
		if err == nil {
			key := step{reply.Turn, reply.Step}
			s.mu.Lock()
			shown := s.streamed[key] && !s.dropped[key]
			delete(s.streamed, key)
			delete(s.dropped, key)
			s.mu.Unlock()
			meta := updateMeta{seq: ev.Seq, turn: reply.Turn, step: reply.Step}
			for _, u := range replyUpdates(reply.Items, shown) {
				s.notify(ctx, u, meta)
			}
		}
	case event.KindTurnEnded:
		if end, err := event.Decode[event.TurnEnded](ev.Body); err == nil {
			s.endTurn(ctx, ev.Seq, end)
			return
		}
	case event.KindSessionEnded:
		s.endSession(ev.Seq)
		return
	default:
		if u, ok := callUpdate(ev); ok {
			s.notify(ctx, u, updateMeta{seq: ev.Seq})
		}
	}
	s.mu.Lock()
	s.next = ev.Seq + 1
	s.mu.Unlock()
}

func (s *stream) endTurn(ctx context.Context, seq int64, end event.TurnEnded) {
	if s.c.optedIn() {
		if err := s.c.client().NotifyExtension(ctx, legionacp.MethodTurnEnded, turnEndedNote(s.sid, seq, end)); err != nil && ctx.Err() == nil {
			s.c.g.opts.Logger.Warn("gateway: notify a turn's end", "session", s.sid, "error", err)
		}
	}
	s.mu.Lock()
	var done []*waiter
	for _, in := range end.InputSeqs {
		done = append(done, s.waiters[in]...)
		delete(s.waiters, in)
	}
	for key := range s.streamed {
		if key.turn <= end.Turn {
			delete(s.streamed, key)
		}
	}
	for key := range s.dropped {
		if key.turn <= end.Turn {
			delete(s.dropped, key)
		}
	}
	s.next = seq + 1
	s.mu.Unlock()
	for _, w := range done {
		w.resolve(turnEnd{seq: seq, body: end})
	}
}

func (s *stream) endSession(seq int64) {
	s.mu.Lock()
	var done []*waiter
	for in, ws := range s.waiters {
		done = append(done, ws...)
		delete(s.waiters, in)
	}
	s.next = seq + 1
	s.mu.Unlock()
	for _, w := range done {
		w.resolve(turnEnd{seq: seq, ended: true})
	}
}

func (s *stream) notify(ctx context.Context, update acp.SessionUpdate, meta updateMeta) {
	if err := s.c.sendUpdate(ctx, s.sid, update, meta); err != nil && ctx.Err() == nil {
		s.c.g.opts.Logger.Warn("gateway: send a session update", "session", s.sid, "error", err)
	}
}

type turnEnd struct {
	seq   int64
	body  event.TurnEnded
	ended bool
}

type waiter struct {
	once sync.Once
	done chan struct{}
	end  turnEnd
}

func (w *waiter) resolve(end turnEnd) {
	w.once.Do(func() {
		w.end = end
		close(w.done)
	})
}

func (s *stream) waitTurn(ctx context.Context, seq int64) (turnEnd, error) {
	w := &waiter{done: make(chan struct{})}
	s.mu.Lock()
	s.waiters[seq] = append(s.waiters[seq], w)
	sent := s.next
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.waiters[seq] = slices.DeleteFunc(s.waiters[seq], func(o *waiter) bool { return o == w })
		if len(s.waiters[seq]) == 0 {
			delete(s.waiters, seq)
		}
		s.mu.Unlock()
	}()
	if err := s.findEnd(ctx, w, seq, sent); err != nil {
		return turnEnd{}, err
	}
	select {
	case <-w.done:
		return w.end, nil
	case <-ctx.Done():
		return turnEnd{}, ctx.Err()
	}
}

func (s *stream) findEnd(ctx context.Context, w *waiter, seq, until int64) error {
	for from := seq + 1; from < until; {
		evs, err := s.c.g.log.Range(ctx, s.sid, from, min(from+pageSize, until)-1)
		if err != nil {
			return logError(s.sid, err)
		}
		if len(evs) == 0 {
			return nil
		}
		for _, ev := range evs {
			if end, ok := answers(ev, seq); ok {
				w.resolve(end)
				return nil
			}
		}
		from = evs[len(evs)-1].Seq + 1
	}
	return nil
}
