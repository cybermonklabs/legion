package natscallout

import (
	"context"
	"fmt"
	"sync/atomic"

	"github.com/nats-io/nats.go"
)

type room struct {
	name              string
	slots             chan struct{}
	waiting, refusing atomic.Int64
}

func newRoom(name string, slots int) *room {
	return &room{name: name, slots: make(chan struct{}, slots)}
}

func (s *Service) rooms() []*room { return []*room{s.sessions, s.services} }

func (s *Service) roomOf(kind string) *room {
	switch kind {
	case credentialService, credentialClickHouse:
		return s.services
	}
	return s.sessions
}

func waitingRefusal(room string, bound int) *Refusal {
	return refuse(labelWaitingBound, fmt.Sprintf("%d requests already wait in the %s' room for a decision slot on this replica, the most it holds", bound, room))
}

func (s *Service) deliver(msg *nats.Msg) {
	if s.settings.holdDelivery != nil {
		s.settings.holdDelivery()
	}
	if len(msg.Data) > maxRequestBytes {
		if s.answer.drops.add(dropTooLarge) {
			s.answer.drops.note(dropTooLarge, fmt.Sprintf("%d bytes, over the limit of %d", len(msg.Data), maxRequestBytes))
		}
		return
	}
	received := receipt{at: s.clock.Now(), now: s.answer.deps.now()}
	s.wait.Add(1)
	s.opening <- struct{}{}
	go func() {
		defer s.wait.Done()
		asked, opened := s.answer.open(msg, received)
		<-s.opening
		if opened {
			s.queue(asked, s.roomOf(asked.kind))
		}
	}()
}

func (s *Service) queue(asked question, room *room) {
	if room.waiting.Add(1) <= int64(s.settings.maxWaiting) {
		turn := &turn{deciding: room.slots, committing: s.commits, ends: asked.received.at.Add(s.settings.budget)}
		ctx, cancel := s.clock.WithDeadline(context.Background(), turn.ends)
		defer cancel()
		defer turn.leave()
		_ = turn.take(ctx, turn.deciding)
		room.waiting.Add(-1)
		s.answer.answer(asked, s.answer.decideWithin(ctx, turn))
		return
	}
	room.waiting.Add(-1)
	if room.refusing.Add(1) <= int64(s.settings.maxRefusing) {
		defer room.refusing.Add(-1)
		s.answer.answer(asked, refuseWith(waitingRefusal(room.name, s.settings.maxWaiting)))
		return
	}
	room.refusing.Add(-1)
	if s.answer.drops.add(dropPastBounds) {
		s.answer.drops.note(dropPastBounds, "past both bounds of the "+room.name+"' room on this replica")
	}
}
