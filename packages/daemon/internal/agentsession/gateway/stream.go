package gateway

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

// pageSize is how many events one Range read asks for.
const pageSize = 256

// liveBuffer is the most live sink events a stream holds for a client that has not read them yet.
// The stream holds only those offered and not yet sent, so an idle stream holds none.
const liveBuffer = 1024
const liveBufferBytes = 1 << 20

const (
	liveBatchPieces = 32
	liveBatchBytes  = 32 << 10
	liveBatchWait   = 8 * time.Millisecond
)

// live is one event of the live sink: a token delta, a failed attempt's notice, or a wait.
type live struct {
	turn, step int
	thought    bool
	text       string
	failed     bool
	waitUntil  *time.Time
	more       []string
	moreBytes  int
	charge     int64
}

// stream carries one session's committed events to one connection, in seq order, from the seq
// it started at. A single goroutine (pump) reads the log and writes the client, so the client
// reads events in the log's order and token deltas before the reply they belong to.
type stream struct {
	c   *conn
	sid uuid.UUID

	kick         chan struct{}
	stateChanged chan struct{}
	failed       chan struct{}
	failure      error // read only after failed closes
	unreadableAt int64 // owned by the pump
	// lived signals the pump that queued holds live events.
	lived chan struct{}
	// held holds live events of steps after the reply the pump is sending (drainLive); only the
	// pump touches it.
	held []live

	mu           sync.Mutex
	queued       []live
	livePackets  int // queued, held, or currently being written
	liveBytes    int
	liveCharge   int64
	liveBoundary bool // a log update separates the next delta from the queued tail
	// next is the seq the pump reads next.
	next       int64
	waiters    map[int64][]*waiter
	quarantine string
	// streamed holds the replies whose deltas reached the client; dropped, those it lost some of.
	streamed map[step]bool
	dropped  map[step]bool
	// ended is set once the pump sent the session's end; the pump then retires the stream.
	ended bool
}

type step struct{ turn, step int }

func newStream(c *conn, sid uuid.UUID, next int64) *stream {
	s := &stream{
		c:            c,
		sid:          sid,
		kick:         make(chan struct{}, 1),
		stateChanged: make(chan struct{}, 1),
		failed:       make(chan struct{}),
		lived:        make(chan struct{}, 1),
		next:         next,
		waiters:      map[int64][]*waiter{},
		streamed:     map[step]bool{},
		dropped:      map[step]bool{},
	}
	s.kickNow()
	s.kickState()
	return s
}

func (s *stream) kickNow() {
	s.mu.Lock()
	s.liveBoundary = true
	s.mu.Unlock()
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

func (s *stream) kickState() {
	select {
	case s.stateChanged <- struct{}{}:
	default:
	}
}

func (s *stream) offerLive(l live) {
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return
	}
	// Count all unsent live data, including a batch blocked on the peer's
	// socket. Admit a single large provider delta if no other text is pending.
	if s.livePackets != 0 && s.liveBytes+len(l.text) > liveBufferBytes {
		s.dropped[step{l.turn, l.step}] = true
		s.mu.Unlock()
		return
	}
	n := len(s.queued)
	merge := !s.liveBoundary && n != 0 && s.queued[n-1].canExtend(l)
	if !merge && s.livePackets == liveBuffer {
		s.dropped[step{l.turn, l.step}] = true
		s.mu.Unlock()
		return
	}
	// Charge backing text and bookkeeping even for an empty fragment.
	l.charge = int64(len(l.text)) + 128
	if !s.c.reserveLive(l.charge) {
		s.mu.Unlock()
		return
	}
	s.liveCharge += l.charge
	if merge {
		last := &s.queued[n-1]
		last.more = append(last.more, l.text)
		last.moreBytes += len(l.text)
		last.charge += l.charge
		s.liveBytes += len(l.text)
		s.mu.Unlock()
		return
	}
	s.queued = append(s.queued, l)
	s.livePackets++
	s.liveBytes += len(l.text)
	s.liveBoundary = false
	s.mu.Unlock()
	select {
	case s.lived <- struct{}{}:
	default:
	}
}

// canExtend admits only adjacent text of the same step and kind. Attempt
// failures and waits are protocol boundaries, not prose.
func (l *live) canExtend(next live) bool {
	return !l.failed && !next.failed && l.waitUntil == nil && next.waitUntil == nil &&
		l.turn == next.turn && l.step == next.step && l.thought == next.thought &&
		len(l.more)+1 < liveBatchPieces && len(l.text)+l.moreBytes+len(next.text) <= liveBatchBytes
}

// takeLive answers the queued live events, in the order they were offered, and empties the queue.
func (s *stream) takeLive() []live {
	s.mu.Lock()
	queued := s.queued
	s.queued = nil
	s.mu.Unlock()
	for i := range queued {
		l := &queued[i]
		if len(l.more) == 0 {
			continue
		}
		var b strings.Builder
		b.Grow(len(l.text) + l.moreBytes)
		b.WriteString(l.text)
		for _, text := range l.more {
			b.WriteString(text)
		}
		l.text, l.more, l.moreBytes = b.String(), nil, 0
	}
	return queued
}

// pump reads the log from next on each kick and sends the client what each event shows, until
// the connection ends or the pump sent the session's end.
func (s *stream) pump() {
	defer func() {
		if recover() != nil {
			s.c.g.opts.Logger.Error("gateway: recovered a session stream panic", "session", s.sid, "stack", string(debug.Stack()))
			const why = "this gateway failed while showing the session; reconnect to read it again"
			s.failure = internal(errors.New(why))
			s.notify(s.c.ctx, acp.UpdateAgentMessageText("\n[Transcript stopped: "+why+"]\n"), updateMeta{})
			close(s.failed)
			s.detach(false)
		}
	}()
	ctx := s.c.ctx
	var timer *time.Timer
	var flush <-chan time.Time
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.lived:
			if flush != nil {
				continue
			}
		case <-flush:
			flush = nil
		case <-s.stateChanged:
			s.refreshQuarantine(ctx)
		case <-s.kick:
			if !s.drainForPump(ctx) {
				return
			}
			if timer != nil {
				timer.Stop()
			}
			flush = nil
		}
		// Prefer a committed update if it arrived beside a live wake or timer.
		select {
		case <-s.kick:
			if !s.drainForPump(ctx) {
				return
			}
		default:
		}
		queued := s.takeLive()
		if len(queued) == 0 {
			continue
		}
		// Send the first piece immediately. Only further pieces in this burst
		// wait for the fixed coalescing window.
		for i := range queued {
			s.sendLive(ctx, queued[i])
			queued[i] = live{}
		}
		if timer == nil {
			timer = time.NewTimer(liveBatchWait)
		} else {
			timer.Reset(liveBatchWait)
		}
		flush = timer.C
	}
}

func (s *stream) refreshQuarantine(ctx context.Context) {
	head, err := s.c.g.log.Head(ctx, s.sid)
	reason := head.QuarantineReason
	if err != nil && reason == "" {
		if ctx.Err() == nil {
			s.c.g.opts.Logger.Warn("gateway: read session scheduling state", "session", s.sid, "error", err)
		}
		return
	}
	s.unreadableAt = head.UnreadableAt
	if reason != "" {
		// A turn could have ended before quarantine but its commit notice and
		// the state notice can be coalesced. Give committed ends priority.
		if err := s.drain(ctx, s.unreadableAt); err != nil && ctx.Err() == nil {
			s.c.g.opts.Logger.Warn("gateway: read events before quarantine", "session", s.sid, "error", err)
		}
	}
	s.mu.Lock()
	changed := s.quarantine != reason
	s.quarantine = reason
	var pending map[int64][]*waiter
	if reason != "" {
		pending = s.waiters
		s.waiters = make(map[int64][]*waiter)
	}
	s.mu.Unlock()
	if changed && reason != "" {
		text := "\n[Session set aside: " + reason + "]\n"
		if s.unreadableAt > 0 {
			text += fmt.Sprintf("[Transcript stopped before event %d.]\n", s.unreadableAt)
		}
		s.notify(ctx, acp.UpdateAgentMessageText(text), updateMeta{})
	} else if changed {
		s.notify(ctx, acp.UpdateAgentMessageText("\n[Session released.]\n"), updateMeta{})
	}
	if reason != "" {
		for _, ws := range pending {
			for _, w := range ws {
				w.resolve(turnEnd{quarantine: reason})
			}
		}
	}
}

// drainForPump sends what the log committed below the first event this gateway cannot read, and
// reports whether the pump goes on: not after the session's end, nor at an event layout it cannot
// read, where the stream fails with the reason.
func (s *stream) drainForPump(ctx context.Context) bool {
	if err := s.drain(ctx, s.unreadableAt); err != nil && ctx.Err() == nil {
		if errors.Is(err, event.ErrUnsupportedLayout) {
			s.failure = actorRefusal(s.sid.String(), legionacp.ErrUnsupportedEvent, err.Error())
			s.notify(ctx, acp.UpdateAgentMessageText("\n[Transcript stopped: "+err.Error()+"]\n"), updateMeta{})
			close(s.failed)
			return false
		}
		s.c.g.opts.Logger.Error("gateway: stream a session", "session", s.sid, "error", err)
	}
	s.mu.Lock()
	ended := s.ended
	s.mu.Unlock()
	if ended {
		s.retire()
	}
	return !ended
}

// retire lets the stream of an ended session go, so a long connection holds no stream and no
// pump of the sessions it streamed that ended, only their ids (conn.ended): the connection and
// the gateway forget the stream. A prompt that waits on it later still meets the end, which
// waitTurn reads from the log below next; one that waits on the session through the connection
// reads the log for it (conn.waitTurn).
func (s *stream) retire() {
	// A session can retire while its connection keeps other subscriptions.
	// Return any budget for live data made obsolete by the session's end.
	s.mu.Lock()
	s.queued, s.held = nil, nil
	s.c.releaseLive(s.liveCharge)
	s.livePackets, s.liveBytes, s.liveCharge = 0, 0, 0
	s.mu.Unlock()
	s.detach(true)
}

// detach lets the stream go from its connection and the gateway. It takes no stream lock: the
// pump's panic recovery calls it, and a panic can leave that lock held.
func (s *stream) detach(ended bool) {
	s.c.mu.Lock()
	if s.c.streams[s.sid] == s {
		delete(s.c.streams, s.sid)
		if ended {
			s.c.ended[s.sid] = true
		}
	}
	s.c.mu.Unlock()
	s.c.g.detach(s)
}

// drain sends every committed event from next to the log's head.
func (s *stream) drain(ctx context.Context, before int64) error {
	defer s.flushHeld(ctx)
	s.mu.Lock()
	next := s.next
	s.mu.Unlock()
	for {
		if before > 0 && next >= before {
			return nil
		}
		last := next + pageSize - 1
		if before > 0 {
			last = min(last, before-1)
		}
		evs, err := s.c.g.log.Range(ctx, s.sid, next, last)
		if err != nil {
			return fmt.Errorf("read from seq %d: %w", next, err)
		}
		for _, ev := range evs {
			if err := ev.CheckLayout(); err != nil {
				return err
			}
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
	clear(s.held[len(keep):])
	s.held = keep
	for _, l := range s.takeLive() {
		if later(l) {
			s.held = append(s.held, l)
		} else {
			s.sendLive(ctx, l)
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
	s.mu.Lock()
	s.livePackets--
	s.liveBytes -= len(l.text)
	s.liveCharge -= l.charge
	s.c.releaseLive(l.charge)
	s.mu.Unlock()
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
			if u, ok := historyFailureUpdate(reply); ok {
				s.notify(ctx, u, meta)
			}
		}
	case event.KindCheckpoint:
		type recovery struct {
			HistoryRefusalSeq int64 `json:"history_refusal_seq"`
		}
		if cp, err := event.Decode[recovery](ev.Body); err == nil && cp.HistoryRefusalSeq != 0 {
			s.notify(ctx, acp.UpdateAgentMessageText("\n["+event.HistoryRecoveryNotice+"]\n"), updateMeta{seq: ev.Seq, checkpoint: true})
		}
	case event.KindCompactionFailed:
		if u, ok := historyRepairFailureUpdate(ev); ok {
			s.notify(ctx, u, updateMeta{seq: ev.Seq})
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
	s.ended = true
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

// turnEnd is what answers a prompt: a turn_ended event, its seq and body, or the session_ended
// event that came first.
type turnEnd struct {
	seq        int64
	body       event.TurnEnded
	ended      bool
	quarantine string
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
	reason := s.quarantine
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
	if reason != "" {
		w.resolve(turnEnd{quarantine: reason})
	}
	select {
	case <-w.done:
		if w.end.quarantine != "" {
			return turnEnd{}, quarantinedError(s.sid, w.end.quarantine)
		}
		return w.end, nil
	case <-s.failed:
		if s.failure != nil {
			return turnEnd{}, s.failure
		}
		return turnEnd{}, internal(errors.New("the gateway stopped streaming this session; reconnect to retry"))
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
			if end, ok := answers(ev, seq); ok {
				w.resolve(end)
				return nil
			}
		}
		from = evs[len(evs)-1].Seq + 1
	}
	return nil
}
