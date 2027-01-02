package gateway

import (
	"context"
	"errors"
	"slices"
	"sync"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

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
		if err == nil && in.SettledBy != 0 {
			s.settleInput(ev.Seq, in.SettledBy)
			return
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
	case event.KindStopComplete:
		if stop, err := event.Decode[event.StopComplete](ev.Body); err == nil {
			s.endStop(ctx, ev.Seq, stop)
			return
		}
	default:
		if u, ok := callUpdate(ev); ok {
			s.notify(ctx, u, updateMeta{seq: ev.Seq})
		}
	}
	s.mu.Lock()
	s.advanceLocked(ev.Seq + 1)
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
	s.advanceLocked(seq + 1)
	s.mu.Unlock()
	for _, w := range done {
		w.resolve(turnEnd{seq: seq, body: end})
	}
}

func (s *stream) endStop(ctx context.Context, seq int64, stop event.StopComplete) {
	if s.c.optedIn() {
		note := legionacp.StopComplete{
			SessionID: s.sid.String(), Seq: seq, RequestSeq: stop.RequestSeq,
			DeliveryID: stop.DeliveryID, SettledInputSeqs: stop.SettledInputSeqs,
		}
		if err := s.c.client().NotifyExtension(ctx, legionacp.MethodStopComplete, note); err != nil && ctx.Err() == nil {
			s.c.g.opts.Logger.Warn("gateway: notify a stop's completion", "session", s.sid, "error", err)
		}
	}
	s.mu.Lock()
	var done []*waiter
	for _, inputSeq := range stop.SettledInputSeqs {
		done = append(done, s.waiters[inputSeq]...)
		delete(s.waiters, inputSeq)
	}
	s.advanceLocked(seq + 1)
	s.mu.Unlock()
	for _, w := range done {
		w.resolve(turnEnd{seq: seq, stopped: &stop})
	}
}

func (s *stream) settleInput(seq, requestSeq int64) {
	s.mu.Lock()
	done := s.waiters[seq]
	delete(s.waiters, seq)
	s.advanceLocked(seq + 1)
	s.mu.Unlock()
	for _, w := range done {
		w.resolve(turnEnd{stopped: &event.StopComplete{RequestSeq: requestSeq}})
	}
}

func (s *stream) advanceLocked(next int64) {
	s.next = next
	if s.advanced != nil {
		close(s.advanced)
		s.advanced = nil
	}
}

func (s *stream) waitThrough(ctx context.Context, seq int64) error {
	for {
		s.mu.Lock()
		if s.next > seq {
			s.mu.Unlock()
			return nil
		}
		if s.advanced == nil {
			s.advanced = make(chan struct{})
		}
		advanced := s.advanced
		s.mu.Unlock()
		select {
		case <-advanced:
		case <-s.failed:
			if s.failure != nil {
				return s.failure
			}
			return errors.New("session stream failed before stop completion")
		case <-s.halt:
			return errors.New("session stream ended before stop completion")
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (s *stream) notify(ctx context.Context, update acp.SessionUpdate, meta updateMeta) {
	if err := s.c.sendUpdate(ctx, s.sid, update, meta); err != nil && ctx.Err() == nil {
		s.c.g.opts.Logger.Warn("gateway: send a session update", "session", s.sid, "error", err)
	}
}

type turnEnd struct {
	seq        int64
	body       event.TurnEnded
	stopped    *event.StopComplete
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
