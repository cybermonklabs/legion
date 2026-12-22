package gateway

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

// pageSize is how many events one Range read asks for.
const pageSize = 256

// liveBuffer is how many live sink events a stream holds for a client that has not read them yet.
const liveBuffer = 1024

// live is one event of the live sink: a token delta, a failed attempt's notice, or a wait.
type live struct {
	turn, step int
	thought    bool
	text       string
	failed     bool
	waitUntil  *time.Time
}

// stream carries one session's committed events to one connection, in seq order, from the seq
// it started at. A single goroutine (pump) reads the log and writes the client, so the client
// reads events in the log's order and token deltas before the reply they belong to.
type stream struct {
	c   *conn
	sid uuid.UUID

	kick  chan struct{}
	lives chan live
	// held holds live events of steps after the reply the pump is sending (drainLive); only the
	// pump touches it.
	held []live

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

// pump reads the log from next on each kick and sends the client what each event shows, until
// the connection ends.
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

// drain sends every committed event from next to the log's head.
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

// drainLive sends the live events of reply's step and earlier, held or queued: a driver hands
// over a reply's deltas before it commits the reply, so they go to the client before it. A live
// event of a later step, queued while the pump read the log behind it, waits in held for its own
// step's reply, so it does not show before this step's tool calls.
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

// flushHeld sends the held live events once the pump has read the log to its head: their steps
// have no committed reply yet, so they are the reply streaming now.
func (s *stream) flushHeld(ctx context.Context) {
	for _, l := range s.held {
		s.sendLive(ctx, l)
	}
	s.held = nil
}

// sendLive sends l, placed after the last committed event the stream sent. A failed attempt's
// notice also forgets that the step streamed, so the committed reply shows whole unless the next
// model's attempt streams its own deltas.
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

// attemptFailedText is the notice a client shows after the text of a model's attempt that
// failed part way.
func attemptFailedText(why string) string {
	if why == "" {
		return "\n[This model's reply stopped part way; the next model answers.]\n"
	}
	return "\n[This model's reply stopped part way (" + why + "); the next model answers.]\n"
}

// waitText is the notice a client shows while the turn waits.
func waitText(until time.Time, why string) string {
	text := "\n[Waiting until " + until.UTC().Format(time.RFC3339)
	if why != "" {
		text += ": " + why
	}
	return text + ".]\n"
}

// send shows the client ev, answers the prompts a turn's end answers, and moves next past ev.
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
	case event.KindCheckpoint:
		if r := rewindRef(ev); r != nil {
			s.rewound(ctx, ev.Seq, r)
			return
		}
	default:
		if u, ok := callUpdate(ev); ok {
			s.notify(ctx, u, updateMeta{seq: ev.Seq})
		}
	}
	s.mu.Lock()
	s.next = ev.Seq + 1
	s.mu.Unlock()
}

func (s *stream) rewound(ctx context.Context, seq int64, r *event.RewindRef) {
	// Publish the notice before advancing next: a prompt awakened by the pump or by
	// findEnd must not answer before the notice is sent.
	if s.c.optedIn() {
		n := legionacp.Rewound{SessionID: s.sid.String(), ToSeq: r.ToSeq, Seq: seq}
		if err := s.c.client().NotifyExtension(ctx, legionacp.MethodRewound, n); err != nil && ctx.Err() == nil {
			s.c.g.opts.Logger.Warn("gateway: notify a rewind", "session", s.sid, "error", err)
		}
	} else {
		text := fmt.Sprintf("This session was rewound to event %d. What came after it is no longer part of the conversation; it stays readable with %s.", r.ToSeq, legionacp.MethodHistory)
		s.notify(ctx, acp.UpdateAgentMessageText(text), updateMeta{seq: seq})
	}
	s.mu.Lock()
	var done []*waiter
	for _, input := range r.ClearedInputs {
		done = append(done, s.waiters[input]...)
		delete(s.waiters, input)
	}
	s.next = seq + 1
	s.mu.Unlock()
	for _, w := range done {
		w.resolve(turnEnd{seq: seq, rewound: true})
	}
}

// endTurn tells a client that opted in that the turn ended, then answers each prompt waiting for
// an input the turn took, so a prompt's answer is its turn's last message on the connection and a
// client that closes on the answer has the notification. A prompt that registers while the
// notification goes out still waits on the pump: next moves past the turn's end only when the
// waiters are taken, under the same lock, and a prompt that registers after that finds the end by
// reading the log itself (waitTurn), once the notification is out.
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

func (s *stream) notify(ctx context.Context, update acp.SessionUpdate, meta updateMeta) {
	if err := s.c.sendUpdate(ctx, s.sid, update, meta); err != nil && ctx.Err() == nil {
		s.c.g.opts.Logger.Warn("gateway: send a session update", "session", s.sid, "error", err)
	}
}

// turnEnd is what answers a prompt: the turn_ended that consumed it, the rewind checkpoint that
// cleared it, or the session_ended that left it pending.
type turnEnd struct {
	seq     int64
	body    event.TurnEnded
	ended   bool
	rewound bool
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

// waitTurn waits for the turn_ended that lists input seq, the rewind checkpoint that clears it,
// or the session's end. It registers with the pump first, then checks events already sent so an
// outcome that preceded registration is found too.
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

// findEnd looks after seq and before until for a turn_ended, a rewind checkpoint, or a
// session_ended that answers the prompt.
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
