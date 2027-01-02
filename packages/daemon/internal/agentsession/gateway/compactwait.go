package gateway

import (
	"context"
	"errors"
	"slices"
	"sync"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

type compactOutcome struct {
	Seq  int64  `json:"seq"`
	Kind string `json:"kind"`
}

func (c *conn) compactAndWait(ctx context.Context, actor event.Actor, sid uuid.UUID, meta acp.Meta, method string) (compactOutcome, error) {
	var deliveryID string
	if err := metaValue(meta, legionacp.KeyDeliveryID, &deliveryID); err != nil {
		return compactOutcome{}, err
	}
	committed, err := c.compact(ctx, actor, legionacp.CompactParams{SessionID: sid.String(), DeliveryID: deliveryID, Method: method})
	if err != nil {
		return compactOutcome{}, err
	}
	if committed.QuarantineReason != "" {
		return compactOutcome{}, quarantinedError(sid, committed.QuarantineReason)
	}
	ev, err := c.stream(sid, committed.Seq+1).waitCompaction(ctx, committed.Seq)
	if err != nil {
		return compactOutcome{}, err
	}
	return compactOutcome{Seq: ev.Seq, Kind: string(ev.Kind)}, nil
}

type outcomeWaiter struct {
	after int64
	once  sync.Once
	done  chan struct{}
	ev    event.Event
}

func (w *outcomeWaiter) resolve(ev event.Event) {
	w.once.Do(func() {
		w.ev = ev
		close(w.done)
	})
}

func compactionOutcome(kind event.Kind) bool {
	return kind == event.KindCheckpoint || kind == event.KindCompactionFailed || kind == event.KindSessionEnded
}

func (s *stream) resolveOutcomes(ev event.Event) {
	if !compactionOutcome(ev.Kind) {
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
		w.resolve(ev)
	}
}

func (s *stream) waitCompaction(ctx context.Context, after int64) (event.Event, error) {
	w := &outcomeWaiter{after: after, done: make(chan struct{})}
	s.mu.Lock()
	s.outcomes = append(s.outcomes, w)
	sent := s.next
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
		if i := slices.IndexFunc(evs, func(ev event.Event) bool { return compactionOutcome(ev.Kind) }); i >= 0 {
			w.resolve(evs[i])
			break
		}
		if len(evs) == 0 {
			break
		}
		from = evs[len(evs)-1].Seq + 1
	}
	select {
	case <-w.done:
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
