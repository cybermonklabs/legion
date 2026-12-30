package catchup

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natsgrant"
)

// ApartFor is how long a replica takes every heartbeat by a subscription of its own, from its start and from
// each loss of its answering connection. A NATS server that has not noticed the death of a connection goes on
// giving it a share of the queue, so ApartFor has to be longer than the hub keeps a connection that is dead.
const ApartFor = 91 * time.Second

// begin subscribes to list first, so that a refusal of the heartbeats is the last error of the connection, by which
// subscribed goes. list has the queue from the start: a share of it that a dead connection takes costs a repeat.
func (s *Service) begin(p *logins) error {
	if err := s.subscribeCalls(p); err != nil {
		return err
	}
	s.mu.Lock()
	if s.logins == nil {
		s.apartUntil = s.clock.Now().Add(ApartFor)
	}
	p.turnsAt = s.apartUntil
	s.mu.Unlock()
	if s.clock.Now().Before(p.turnsAt) {
		return s.subscribe(p, &p.own, "")
	}
	return s.subscribe(p, &p.shared, natsgrant.CatchupQueue)
}

func (s *Service) nextTurn(p *logins) (turn <-chan time.Time, stop func() bool) {
	if p.own == nil {
		return nil, func() bool { return false }
	}
	timer := s.clock.NewTimerAt(p.turnsAt)
	return timer.C(), timer.Stop
}

func (s *Service) turn(ctx context.Context, p *logins) {
	if p.shared != nil {
		s.end(p, &p.own)
		return
	}
	p.turnsAt = s.clock.Now().Add(renewAgain)
	if s.subscribe(p, &p.shared, natsgrant.CatchupQueue) != nil {
		return
	}
	if p.subscribed(ctx) != nil {
		s.end(p, &p.shared)
		return
	}
	p.turnsAt = s.clock.Now().Add(overlap)
}

func (s *Service) takeAll(p *logins) {
	s.mu.Lock()
	s.apartUntil = s.clock.Now().Add(ApartFor)
	p.turnsAt = s.apartUntil
	s.mu.Unlock()
	if p.own != nil || s.subscribe(p, &p.own, "") == nil {
		s.end(p, &p.shared)
	}
}

func (s *Service) goWithoutOwn(p *logins, refused error) {
	s.logger.Error("the NATS server refuses catch-up a subscription of its own, so connections that have died can take a share of the heartbeats", "error", natsconn.ConnectionError(refused))
	if p.shared != nil || s.subscribe(p, &p.shared, natsgrant.CatchupQueue) == nil {
		s.end(p, &p.own)
	}
}

func (s *Service) subscribe(p *logins, as **nats.Subscription, queue string) error {
	sub, err := p.answer.QueueSubscribe(natsgrant.CatchupHeartbeats, queue, func(msg *nats.Msg) { s.take(p, msg) })
	if err != nil {
		return fmt.Errorf("subscribe to the heartbeats: %w", err)
	}
	if err := sub.SetPendingLimits(requestsAtOnce, pendingBytes); err != nil {
		return fmt.Errorf("bound the waiting heartbeats: %w", err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	*as = sub
	return nil
}

func (s *Service) end(p *logins, which **nats.Subscription) {
	sub := *which
	if sub == nil {
		return
	}
	s.countDropped(p)
	p.ending.Add(1)
	sub.SetClosedHandler(func(string) { p.ending.Done() })
	_ = sub.Drain()
	p.mu.Lock()
	defer p.mu.Unlock()
	*which = nil
}

func (p *logins) subscriptions() (standing []*nats.Subscription) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, sub := range []*nats.Subscription{p.own, p.shared} {
		if sub != nil {
			standing = append(standing, sub)
		}
	}
	return standing
}

func refusesQueue(err error) bool { return strings.Contains(err.Error(), "using queue") }
