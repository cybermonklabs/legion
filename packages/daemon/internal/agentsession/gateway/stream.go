package gateway

import (
	"context"
	"fmt"
	"slices"
	"sync"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

// pageSize is how many events one Range read asks for.
const pageSize = 256

// deltaBuffer is how many token deltas a stream holds for a client that has not read them yet.
const deltaBuffer = 1024

// stream carries one session's committed events to one connection, in seq order, from the seq
// it started at. A single goroutine (pump) reads the log and writes the client, so the client
// reads events in the log's order and token deltas before the reply they belong to.
type stream struct {
	c   *conn
	sid uuid.UUID

	kick   chan struct{}
	deltas chan Delta

	mu sync.Mutex
	// next is the seq the pump reads next.
	next    int64
	waiters map[int64][]*waiter
	// streamed holds the replies whose deltas reached the client; dropped, those it lost some of.
	streamed map[step]bool
	dropped  map[step]bool
}

type step struct{ turn, step int }

func newStream(c *conn, sid uuid.UUID, next int64) *stream {
	s := &stream{
		c:        c,
		sid:      sid,
		kick:     make(chan struct{}, 1),
		deltas:   make(chan Delta, deltaBuffer),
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

func (s *stream) offerDelta(d Delta) {
	select {
	case s.deltas <- d:
	default:
		s.mu.Lock()
		s.dropped[step{d.Turn, d.Step}] = true
		s.mu.Unlock()
	}
}

// pump reads the log from next on each kick and sends the client what each event shows, until
// the connection ends.
func (s *stream) pump() {
	ctx := s.c.ctx
	for {
		select {
		case <-ctx.Done():
			return
		case d := <-s.deltas:
			s.sendDelta(ctx, d)
		case <-s.kick:
			if err := s.drain(ctx); err != nil && ctx.Err() == nil {
				s.c.g.opts.Logger.Error("gateway: stream a session", "session", s.sid, "error", err)
			}
		}
	}
}

// drain sends every committed event from next to the log's head.
func (s *stream) drain(ctx context.Context) error {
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
				s.drainDeltas(ctx)
			}
			s.send(ctx, ev)
			next = ev.Seq + 1
		}
		if len(evs) < pageSize {
			return nil
		}
	}
}

// drainDeltas sends the deltas already queued: a driver hands over a reply's deltas before it
// commits the reply, so they go to the client before it.
func (s *stream) drainDeltas(ctx context.Context) {
	for {
		select {
		case d := <-s.deltas:
			s.sendDelta(ctx, d)
		default:
			return
		}
	}
}

// sendDelta sends d. A failed attempt's notice also forgets that the step streamed, so the
// committed reply shows whole unless the next model's attempt streams its own deltas.
func (s *stream) sendDelta(ctx context.Context, d Delta) {
	key := step{d.Turn, d.Step}
	if d.Failed {
		s.mu.Lock()
		delete(s.streamed, key)
		s.mu.Unlock()
		s.notify(ctx, acp.UpdateAgentMessageText(attemptFailedText(d.Text)), UpdateMeta{Delta: true, Turn: d.Turn, Step: d.Step, AttemptFailed: true})
		return
	}
	s.mu.Lock()
	s.streamed[key] = true
	s.mu.Unlock()
	update := acp.UpdateAgentMessageText(d.Text)
	if d.Thought {
		update = acp.UpdateAgentThoughtText(d.Text)
	}
	s.notify(ctx, update, UpdateMeta{Delta: true, Turn: d.Turn, Step: d.Step})
}

// attemptFailedText is the notice a client shows after the text of a model's attempt that
// failed part way.
func attemptFailedText(why string) string {
	if why == "" {
		return "\n[This model's reply stopped part way; the next model answers.]\n"
	}
	return "\n[This model's reply stopped part way (" + why + "); the next model answers.]\n"
}

// send shows the client ev, answers the prompts a turn's end answers, and moves next past ev.
func (s *stream) send(ctx context.Context, ev event.Event) {
	switch ev.Kind {
	case event.KindInput:
		in, err := event.Decode[event.Input](ev.Body)
		if err == nil && !s.c.isMine(in.DeliveryID) {
			meta := UpdateMeta{Seq: ev.Seq, Source: string(in.Source), DeliveryID: in.DeliveryID}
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
			meta := UpdateMeta{Seq: ev.Seq, Turn: reply.Turn, Step: reply.Step}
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
			s.notify(ctx, u, UpdateMeta{Seq: ev.Seq})
		}
	}
	s.mu.Lock()
	s.next = ev.Seq + 1
	s.mu.Unlock()
}

// endTurn answers each prompt waiting for an input the turn took, then tells a client that opted
// in that the turn ended. It takes the waiters under the lock that next moves under, so a prompt
// that registers after this finds the end by reading the log itself (waitTurn).
func (s *stream) endTurn(ctx context.Context, seq int64, end event.TurnEnded) {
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
	if !s.c.optedIn() {
		return
	}
	if err := s.c.client().NotifyExtension(ctx, MethodTurnEnded, turnEndedNote(s.sid, seq, end)); err != nil && ctx.Err() == nil {
		s.c.g.opts.Logger.Warn("gateway: notify a turn's end", "session", s.sid, "error", err)
	}
}

// endSession answers every prompt still waiting: no turn of an ended session takes its input.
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

func (s *stream) notify(ctx context.Context, update acp.SessionUpdate, meta UpdateMeta) {
	if err := s.c.sendUpdate(ctx, s.sid, update, meta); err != nil && ctx.Err() == nil {
		s.c.g.opts.Logger.Warn("gateway: send a session update", "session", s.sid, "error", err)
	}
}

// turnEnd is what answers a prompt: a turn_ended event, its seq and body, or the session_ended
// event that came first.
type turnEnd struct {
	seq   int64
	body  event.TurnEnded
	ended bool
}

// waiter is a prompt waiting for the end of the turn that takes its input.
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

// waitTurn waits for the turn_ended that lists input seq, or the session's end. It registers with
// the pump first, so the pump answers it from every event it sends from then on, then reads itself
// the events after seq that the pump had already sent, so an end that came before the
// registration is found too.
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

// findEnd reads the events after seq and before until for a turn_ended that lists seq, or a
// session_ended, and resolves w with it.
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
			switch ev.Kind {
			case event.KindSessionEnded:
				w.resolve(turnEnd{seq: ev.Seq, ended: true})
				return nil
			case event.KindTurnEnded:
				end, err := event.Decode[event.TurnEnded](ev.Body)
				if err == nil && slices.Contains(end.InputSeqs, seq) {
					w.resolve(turnEnd{seq: ev.Seq, body: end})
					return nil
				}
			}
		}
		from = evs[len(evs)-1].Seq + 1
	}
	return nil
}
