package gateway

import (
	"context"
	"encoding/json"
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

const pageSize = 256

const liveBuffer = 1024
const liveBufferBytes = 1 << 20

const (
	liveBatchPieces = 32
	liveBatchBytes  = 32 << 10
	liveBatchWait   = 8 * time.Millisecond
)

type live struct {
	turn, step int
	thought    bool
	text       string
	failed     bool
	waitUntil  *time.Time
	call       *liveCall
	more       []string
	moreBytes  int
	charge     int64
}

type liveCall struct {
	id, name string
	rawInput json.RawMessage
}

func (l *live) size() int {
	n := len(l.text) + l.moreBytes
	if l.call != nil {
		n += len(l.call.id) + len(l.call.name) + len(l.call.rawInput)
	}
	return n
}

type stream struct {
	c   *conn
	sid uuid.UUID

	kick         chan struct{}
	stateChanged chan struct{}
	failed       chan struct{}
	failure      error
	unreadableAt int64
	lived        chan struct{}
	held         []live

	mu           sync.Mutex
	queued       []live
	livePackets  int
	liveBytes    int
	drafts       int
	draftBytes   int
	draftCharge  int64
	announced    map[string]step
	liveCharge   int64
	liveBoundary bool
	next         int64
	waiters      map[int64][]*waiter
	quarantine   string
	streamed     map[step]bool
	dropped      map[step]bool
	ended        bool
	endedTurn    int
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
		announced:    map[string]step{},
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
	if l.call != nil {
		s.offerToolInput(l)
		return
	}
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return
	}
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

func (s *stream) offerToolInput(l live) {
	size := l.size()
	l.charge = int64(size) + 128
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended || l.turn <= s.endedTurn {
		return
	}
	n := len(s.queued)
	if !s.liveBoundary && n != 0 && s.queued[n-1].sameCall(l) {
		last := &s.queued[n-1]
		grown := l.charge - last.charge
		if s.draftBytes-last.size()+size > liveBufferBytes || grown > 0 && !s.c.reserveDraft(grown) {
			return
		}
		if grown < 0 {
			s.c.releaseDraft(-grown)
		}
		s.draftCharge += grown
		s.draftBytes += size - last.size()
		*last = l
		return
	}
	if s.draftBytes+size > liveBufferBytes || s.drafts == liveBuffer || !s.c.reserveDraft(l.charge) {
		return
	}
	s.draftCharge += l.charge
	s.queued = append(s.queued, l)
	s.drafts++
	s.draftBytes += size
	s.liveBoundary = false
	select {
	case s.lived <- struct{}{}:
	default:
	}
}

func (l *live) sameCall(next live) bool {
	return l.call != nil && next.call != nil && l.call.id == next.call.id && l.turn == next.turn && l.step == next.step
}

func (l *live) canExtend(next live) bool {
	return !l.failed && !next.failed && l.waitUntil == nil && next.waitUntil == nil && l.call == nil && next.call == nil &&
		l.turn == next.turn && l.step == next.step && l.thought == next.thought &&
		len(l.more)+1 < liveBatchPieces && len(l.text)+l.moreBytes+len(next.text) <= liveBatchBytes
}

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

func (s *stream) drainForPump(ctx context.Context) bool {
	if err := s.drain(ctx, s.unreadableAt); err != nil && ctx.Err() == nil {
		if errors.Is(err, event.ErrUnsupportedLayout) {
			s.failure = actorRefusal(s.sid.String(), legionacp.ErrUnsupportedEvent, err.Error())
			s.stop()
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

func (s *stream) stop() {
	s.mu.Lock()
	s.ended = true
	s.queued, s.held = nil, nil
	s.c.releaseLive(s.liveCharge)
	s.c.releaseDraft(s.draftCharge)
	s.livePackets, s.liveBytes, s.liveCharge = 0, 0, 0
	s.drafts, s.draftBytes, s.draftCharge = 0, 0, 0
	clear(s.announced)
	s.mu.Unlock()
}

func (s *stream) retire() {
	s.stop()
	s.detach(true)
}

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
	case l.waitUntil == nil && l.call == nil:
		s.streamed[key] = true
	}
	announce, show := false, true
	if l.call != nil {
		_, known := s.announced[l.call.id]
		announce = !known
		show = l.turn > s.endedTurn && (known || len(s.announced) < liveBuffer)
	}
	meta := updateMeta{delta: &legionacp.Delta{After: s.next - 1, Turn: l.turn, Step: l.step, Failed: l.failed, WaitUntil: l.waitUntil}}
	s.mu.Unlock()
	update := acp.UpdateAgentMessageText(l.text)
	switch {
	case l.call != nil:
		update = draftUpdate(l.call, announce)
	case l.failed:
		update = acp.UpdateAgentMessageText(attemptFailedText(l.text))
	case l.waitUntil != nil:
		update = acp.UpdateAgentMessageText(waitText(*l.waitUntil, l.text))
	case l.thought:
		update = acp.UpdateAgentThoughtText(l.text)
	}
	sent := show && s.notify(ctx, update, meta)
	s.mu.Lock()
	if l.call != nil {
		if announce && sent {
			s.announced[l.call.id] = key
		}
		s.drafts--
		s.draftBytes -= l.size()
		s.draftCharge -= l.charge
		s.c.releaseDraft(l.charge)
	} else {
		s.livePackets--
		s.liveBytes -= l.size()
		s.liveCharge -= l.charge
		s.c.releaseLive(l.charge)
	}
	s.mu.Unlock()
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
			if u, ok := historyFailureUpdate(reply); ok {
				s.notify(ctx, u, meta)
			}
			if reply.Fault == nil {
				s.endDrafts(ctx, ev.Seq, reply.Items, func(at step) bool { return at == key })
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
			if call := u.ToolCall; call != nil {
				s.mu.Lock()
				_, drafted := s.announced[string(call.ToolCallId)]
				delete(s.announced, string(call.ToolCallId))
				s.mu.Unlock()
				if drafted {
					u = committedUpdate(call)
				}
			}
			s.notify(ctx, u, updateMeta{seq: ev.Seq})
		}
	}
	s.mu.Lock()
	s.next = ev.Seq + 1
	s.mu.Unlock()
}

func (s *stream) endTurn(ctx context.Context, seq int64, end event.TurnEnded) {
	s.mu.Lock()
	s.endedTurn = max(s.endedTurn, end.Turn)
	s.mu.Unlock()
	s.endDrafts(ctx, seq-1, nil, func(at step) bool { return at.turn <= end.Turn })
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

func (s *stream) endDrafts(ctx context.Context, after int64, reply []event.Item, ends func(step) bool) {
	planned := map[string]bool{}
	answers := map[string]event.Parts{}
	for _, item := range reply {
		switch item.Type {
		case event.ItemFunctionCall:
			planned[item.CallID] = true
		case event.ItemFunctionCallOutput:
			answers[item.CallID] = item.Output
		}
	}
	type draft struct {
		id string
		at step
	}
	var ended []draft
	s.mu.Lock()
	for id, at := range s.announced {
		if _, answered := answers[id]; ends(at) && (answered || !planned[id]) {
			ended = append(ended, draft{id, at})
			delete(s.announced, id)
		}
	}
	s.mu.Unlock()
	slices.SortFunc(ended, func(a, b draft) int { return strings.Compare(a.id, b.id) })
	for _, d := range ended {
		s.notify(ctx, endedDraft(d.id, answers[d.id]), updateMeta{delta: &legionacp.Delta{After: after, Turn: d.at.turn, Step: d.at.step}})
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
	s.ended = true
	s.mu.Unlock()
	for _, w := range done {
		w.resolve(turnEnd{seq: seq, ended: true})
	}
}

func (s *stream) notify(ctx context.Context, update acp.SessionUpdate, meta updateMeta) bool {
	err := s.c.sendUpdate(ctx, s.sid, update, meta)
	if err != nil && ctx.Err() == nil {
		s.c.g.opts.Logger.Warn("gateway: send a session update", "session", s.sid, "error", err)
	}
	return err == nil
}

type turnEnd struct {
	seq        int64
	body       event.TurnEnded
	ended      bool
	quarantine string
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
