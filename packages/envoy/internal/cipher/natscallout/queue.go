package natscallout

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sync/atomic"

	"github.com/nats-io/jwt/v2"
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
		return s.sessions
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
	if s.opening.waiting.Add(1) > int64(maxOpening) {
		s.opening.waiting.Add(-1)
		s.dropPastBounds(fmt.Sprintf("past the %d requests that may wait to be unsealed on this replica", s.settings.maxOpening))
		return
	}
	s.wait.Add(1)
	go func() {
		defer s.wait.Done()
		s.serve(msg, received)
	}()
}

func (s *Service) serve(msg *nats.Msg, received receipt) {
	turn := &turn{committing: s.commits, ends: received.at.Add(s.settings.budget)}
	defer turn.leave()
	select {
	case s.opening.slots <- struct{}{}:
		turn.in = s.opening.slots
	default:
		ctx, cancel := s.clock.WithDeadline(context.Background(), turn.ends)
		_ = turn.take(context.WithoutCancel(ctx), s.opening.slots)
		cancel()
	}
	s.opening.waiting.Add(-1)
	kind, opened := s.answer.open(msg)
	turn.leave()
	if opened {
		s.queue(turn, s.roomOf(kind), msg, received)
	}
}

func (s *Service) queue(turn *turn, room *room, msg *nats.Msg, received receipt) {
	if room.waiting.Add(1) <= int64(s.settings.maxWaiting) {
		ctx, cancel := s.clock.WithDeadline(context.Background(), turn.ends)
		defer cancel()
		turn.deciding = room.slots
		_ = turn.take(ctx, turn.deciding)
		room.waiting.Add(-1)
		s.answer.answer(msg, received, s.answer.decideWithin(ctx, turn))
		return
	}
	room.waiting.Add(-1)
	if room.refusing.Add(1) <= int64(s.settings.maxRefusing) {
		defer room.refusing.Add(-1)
		s.answer.answer(msg, received, refuseWith(waitingRefusal(room.name, s.settings.maxWaiting)))
		return
	}
	room.refusing.Add(-1)
	s.dropPastBounds("past both bounds of the " + room.name + "' room on this replica")
}

func (s *Service) dropPastBounds(detail string) {
	if s.answer.drops.add(dropPastBounds) {
		s.answer.drops.note(dropPastBounds, detail)
	}
}

func (a *answerer) open(msg *nats.Msg) (kind string, opened bool) {
	if serverXKey := msg.Header.Get(serverXKeyHeader); serverXKey != "" {
		data, err := a.xkey.Open(msg.Data, serverXKey)
		if err != nil {
			if a.drops.add(dropUnopened) {
				a.drops.note(dropUnopened, "did not open with the service's curve key: "+err.Error())
			}
			return "", false
		}
		msg.Data = data
	}
	return uncheckedKind(msg.Data), true
}

func decodeUnchecked(request []byte) (*jwt.AuthorizationRequestClaims, error) {
	var claims jwt.AuthorizationRequestClaims
	payload, err := base64.RawURLEncoding.DecodeString(string(bytes.Split(request, []byte("."))[1]))
	if err != nil {
		return nil, err
	}
	return &claims, json.Unmarshal(payload, &claims)
}

func uncheckedKind(request []byte) string {
	parts := bytes.Split(request, []byte("."))
	if len(parts) != 3 {
		return credentialNone
	}
	var claims struct {
		NATS struct {
			ConnectOptions jwt.ConnectOptions `json:"connect_opts"`
		} `json:"nats"`
	}
	payload, err := base64.RawURLEncoding.DecodeString(string(parts[1]))
	if err != nil || json.Unmarshal(payload, &claims) != nil {
		return credentialNone
	}
	asks := claims.NATS.ConnectOptions
	return credentialKind(Request{Token: asks.Token, Sig: asks.SignedNonce, User: asks.Username, Password: asks.Password})
}
