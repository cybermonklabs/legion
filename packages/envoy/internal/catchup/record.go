package catchup

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/presence"
)

const (
	recordEvery    = 15 * time.Second
	recordAgain    = 5 * time.Second
	failureWindow  = 30 * time.Second
	presenceWindow = 55 * time.Second
)

var (
	errDropped    = errors.New("the replica dropped heartbeats")
	errAway       = fmt.Errorf("the replica has not been subscribed to the heartbeats for %s without a break", AttendsFor)
	errNoPresence = fmt.Errorf("the replica has stored no presence in the last %s", presenceWindow)
)

type heldBack struct {
	left time.Duration
	error
}

func (s *Service) keepRecord(ctx context.Context) {
	for {
		outcome, err := s.writeRecord(ctx)
		if ctx.Err() != nil {
			return
		}
		s.series.recordTries.Set(float64(s.clock.Now().Unix()), outcome)
		switch {
		case errors.Is(err, presence.ErrNoBucket) || errors.Is(err, presence.ErrNoDirectGet):
			s.recordRead = false
			s.report(listenerwire.HealthDegraded, err.Error())
		case !s.recordRead:
			s.report(listenerwire.HealthStarting, err.Error())
		default:
			s.report(listenerwire.HealthHealthy, "")
		}
		next := recordAgain
		if held := (heldBack{}); errors.As(err, &held) {
			next = min(next, held.left)
		}
		switch {
		case err != nil:
			s.recordWaits(err.Error())
		case outcome == recordWritten:
			next = recordEvery
			s.recordWaits("")
		}
		if !s.sleep(ctx, next) {
			return
		}
	}
}

func (s *Service) keepNoting(ctx context.Context) {
	for {
		s.attendance.note(s.clock.Now())
		if !s.sleep(ctx, noteEvery) {
			return
		}
	}
}

func (s *Service) sleep(ctx context.Context, lasts time.Duration) bool {
	timer := s.clock.NewTimer(lasts)
	defer timer.Stop()
	select {
	case <-timer.C():
	case <-ctx.Done():
		return false
	}
	return true
}

func (s *Service) writeRecord(ctx context.Context) (outcome string, err error) {
	p, release := s.hold()
	defer release()
	s.countDropped(p)
	ctx, cancel := clock.WithShownTimeout(s.clock, ctx, storeTimeout)
	defer cancel()
	last, err := s.lastServiceRecord(ctx, p.store.Conn)
	if err != nil {
		return recordFailed, err
	}
	s.recordRead = true
	s.mu.Lock()
	s.recordedAt, s.recordsSince = last.StoredAt, last.Since
	s.mu.Unlock()
	if err := s.takesHeartbeats(ctx); err != nil {
		return recordHeldBack, err
	}
	_, err = s.storeServiceRecord(ctx, p.store.Conn, last)
	switch {
	case errors.Is(err, jetstream.ErrKeyRevisionMismatch):
		return recordOtherFaster, nil
	case err != nil:
		return recordFailed, err
	}
	s.mu.Lock()
	s.recordedAt = s.clock.Now()
	s.mu.Unlock()
	return recordWritten, nil
}

func (s *Service) lastServiceRecord(ctx context.Context, conn *nats.Conn) (presence.ServiceRecord, error) {
	return stores.Request(ctx, conn, s.requestPlaces, stores.Readiness, func() (presence.ServiceRecord, error) {
		write, err := s.requestPlaces.TakeWrite(ctx, stores.Readiness)
		if err != nil {
			return presence.ServiceRecord{}, err
		}
		defer write.Release()
		return presence.LastServiceRecord(ctx, conn, native.ReadServiceKey)
	})
}

func (s *Service) storeServiceRecord(ctx context.Context, conn *nats.Conn, last presence.ServiceRecord) (uint64, error) {
	revision, _, err := bus.Bounded(ctx, conn, func() (uint64, error) {
		write, err := s.requestPlaces.TakeWrite(ctx, stores.Readiness)
		if err != nil {
			return 0, err
		}
		defer write.Release()
		return presence.WriteServiceRecord(ctx, conn, native.ReadServiceKey, last)
	})
	return revision, err
}

func (s *Service) takesHeartbeats(ctx context.Context) error {
	if err := s.attend(ctx); err != nil {
		return err
	}
	now := s.clock.Now()
	if left := s.attendance.enoughIn(now); left > 0 {
		return heldBack{left, errAway}
	}
	s.mu.Lock()
	failed, storedAt := s.failure, s.presenceStoredAt
	s.mu.Unlock()
	if left := failed.at.Add(failureWindow).Sub(now); failed.err != nil && left > 0 {
		return heldBack{left, fmt.Errorf("a presence was not confirmed as written in the last %s: %w", failureWindow, failed.err)}
	}
	if s.settings.RecordNeedsHeartbeats && elapsed(storedAt, now) > presenceWindow {
		return errNoPresence
	}
	return nil
}

func (s *Service) timestamp(at *time.Time) func() float64 {
	return func() float64 {
		s.mu.Lock()
		defer s.mu.Unlock()
		if at.IsZero() {
			return 0
		}
		return float64(at.UnixMilli()) / 1000
	}
}

func (s *Service) recordWaits(why string) {
	if why == s.waiting {
		return
	}
	s.waiting = why
	if why == "" {
		s.logger.Info("catch-up writes its own record again")
		return
	}
	s.logger.Warn("catch-up does not write its own record", "reason", why)
}

func (s *Service) countDropped(p *logins) {
	more := 0
	for _, sub := range p.subscriptions() {
		dropped, err := sub.Dropped()
		if err != nil {
			continue
		}
		p.mu.Lock()
		more += max(0, dropped-p.dropped[sub])
		p.dropped[sub] = max(p.dropped[sub], dropped)
		p.mu.Unlock()
	}
	if more <= 0 {
		return
	}
	s.series.dropped.Add(int64(more))
	s.sayAtTimes("heartbeats_dropped", "catch-up could not take heartbeats as fast as they came", "dropped", more)
	s.failed(errDropped)
}
