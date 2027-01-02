package gateway

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

type compactOutcome struct {
	Seq    int64  `json:"seq"`
	Kind   string `json:"kind"`
	Method string `json:"method,omitempty"`
	Reason string `json:"reason,omitempty"`
}

func (c *conn) compactAndWait(ctx context.Context, actor event.Actor, sid uuid.UUID, meta acp.Meta, name string) (compactOutcome, error) {
	var deliveryID string
	if err := metaValue(meta, legionacp.KeyDeliveryID, &deliveryID); err != nil {
		return compactOutcome{}, err
	}
	method, err := compactMethod(name)
	if err != nil {
		return compactOutcome{}, err
	}
	body := event.CompactRequested{DeliveryID: deliveryID, Method: method}
	seq, _, err := c.appendRequest(ctx, sid, actor, event.KindCompactRequested, body, sessionlog.AppendOpts{RequireRunnable: true})
	if err != nil {
		return compactOutcome{}, err
	}
	ev, err := c.stream(sid, seq+1).waitCompaction(ctx, seq)
	if err != nil {
		return compactOutcome{}, err
	}
	return outcomeOf(sid, ev)
}

func outcomeOf(sid uuid.UUID, ev event.Event) (compactOutcome, error) {
	out := compactOutcome{Seq: ev.Seq, Kind: string(ev.Kind)}
	switch ev.Kind {
	case event.KindCheckpoint:
		cp, err := event.Decode[event.Checkpoint](ev.Body)
		if err != nil {
			return compactOutcome{}, internal(err)
		}
		out.Method = string(cp.Method)
	case event.KindCompactionFailed:
		f, err := event.Decode[event.CompactionFailed](ev.Body)
		if err != nil {
			return compactOutcome{}, internal(err)
		}
		out.Reason = compactionFailureText(f)
	default:
		return compactOutcome{}, endedError(sid, fmt.Sprintf("the session ended at seq %d before its compaction finished", ev.Seq))
	}
	return out, nil
}

type outcomeWaiter struct {
	after      int64
	once       sync.Once
	done       chan struct{}
	ev         event.Event
	quarantine string
}

func (w *outcomeWaiter) resolve(ev event.Event, quarantine string) {
	w.once.Do(func() {
		w.ev, w.quarantine = ev, quarantine
		close(w.done)
	})
}

func compactionOutcome(ev event.Event) bool {
	switch ev.Kind {
	case event.KindCompactionFailed, event.KindSessionEnded:
		return true
	case event.KindCheckpoint:
		cp, err := event.Decode[event.Checkpoint](ev.Body)
		return err != nil || cp.Method != event.MethodOpen
	}
	return false
}

func (s *stream) resolveOutcomes(ev event.Event) {
	if !compactionOutcome(ev) {
		return
	}
	s.mu.Lock()
	var done []*outcomeWaiter
	for _, w := range s.outcomes {
		if ev.Seq > w.after {
			done = append(done, w)
		}
	}
	s.mu.Unlock()
	for _, w := range done {
		w.resolve(ev, "")
	}
}

func (s *stream) strandOutcomes(reason string) {
	s.mu.Lock()
	stranded := s.outcomes
	s.outcomes = nil
	s.mu.Unlock()
	for _, w := range stranded {
		w.resolve(event.Event{}, reason)
	}
}

func (s *stream) waitCompaction(ctx context.Context, after int64) (event.Event, error) {
	w := &outcomeWaiter{after: after, done: make(chan struct{})}
	s.mu.Lock()
	s.outcomes = append(s.outcomes, w)
	sent, reason := s.next, s.quarantine
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.outcomes = slices.DeleteFunc(s.outcomes, func(o *outcomeWaiter) bool { return o == w })
		s.mu.Unlock()
	}()
	for from := after + 1; from < sent; {
		evs, err := s.c.g.log.Range(ctx, s.sid, from, min(from+pageSize, sent)-1)
		if err != nil {
			return event.Event{}, logError(s.sid, err)
		}
		if i := slices.IndexFunc(evs, compactionOutcome); i >= 0 {
			w.resolve(evs[i], "")
			break
		}
		if len(evs) == 0 {
			break
		}
		from = evs[len(evs)-1].Seq + 1
	}
	if reason != "" {
		w.resolve(event.Event{}, reason)
	}
	select {
	case <-w.done:
		if w.quarantine != "" {
			return event.Event{}, quarantinedError(s.sid, w.quarantine)
		}
		return w.ev, nil
	case <-s.failed:
		if s.failure != nil {
			return event.Event{}, s.failure
		}
		return event.Event{}, internal(errors.New("the gateway stopped streaming this session; reconnect to retry"))
	case <-ctx.Done():
		return event.Event{}, ctx.Err()
	}
}
