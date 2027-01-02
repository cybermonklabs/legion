package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
)

const defaultSessionConsumerSweepInterval = 5 * time.Minute

const sessionConsumerSweepCap = 256

type sweptSessions interface {
	CacheReady() bool
	Servable() error
	NeedsRead() bool
	Lookup(sessionID string) (session.SessionEntry, session.State)
}

type sessionRecordEnds interface {
	OnLapse(lapsed func(sessionID string)) (stop func())
	OnDelete(deleted func(sessionID string)) (stop func())
}

type sessionConsumerSweep struct {
	delivery *sessionDelivery
	sessions sweptSessions
	deps     *listenerDeps
	relays   *sessionRelays
	logger   *logging.Logger

	mu        sync.Mutex
	arms      uint64
	settled   bool
	settledAt uint64
	owed      bool
	termList  map[string]*jetstream.ConsumerInfo
}

func newSessionConsumerSweep(edge *edgeGrant, delivery *sessionDelivery, sessions sweptSessions, deps *listenerDeps, relays *sessionRelays, logger *logging.Logger) *sessionConsumerSweep {
	if edge != nil {
		return nil
	}
	sweep := &sessionConsumerSweep{delivery: delivery, sessions: sessions, deps: deps, relays: relays, logger: logger}
	relays.sweep = sweep
	return sweep
}

func startSessionConsumerSweep(ctx context.Context, clk clock.Clock, delivery *sessionDelivery, deps *listenerDeps, sweep *sessionConsumerSweep, interval, phase time.Duration) <-chan struct{} {
	if sweep == nil {
		return startSweep(ctx, clk, interval, phase, func(ctx context.Context) { delivery.retryFailedDeletes(ctx, deps, nil) })
	}
	return startSweep(ctx, clk, interval, phase, func(ctx context.Context) {
		delivery.retryFailedDeletes(ctx, deps, sweep.relays.termContext)
		sweep.pass(ctx)
	})
}

func startEndedSessionPrune(ctx context.Context, clk clock.Clock, delivery *sessionDelivery, sweepInterval, phase time.Duration) <-chan struct{} {
	delivery.looks.keepEndedFor(2 * sweepInterval)
	return startSweep(ctx, clk, sweepInterval, phase, func(context.Context) { delivery.looks.prune(clk.Now()) })
}

func (s *sessionConsumerSweep) observeEnds(ctx context.Context, ends sessionRecordEnds) func() {
	if s == nil {
		return func() {}
	}
	stopLapse := ends.OnLapse(s.lapsed)
	stopDelete := ends.OnDelete(s.delivery.keepObserved)
	stop := sync.OnceFunc(func() {
		stopLapse()
		stopDelete()
	})
	onCancel := context.AfterFunc(ctx, stop)
	return func() {
		onCancel()
		stop()
	}
}

func (s *sessionConsumerSweep) lapsed(string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.armLocked()
}

func (s *sessionConsumerSweep) armLocked() { s.arms++ }

func (s *sessionConsumerSweep) pendingLocked() bool { return !s.settled || s.arms != s.settledAt }

func (s *sessionConsumerSweep) settleLocked(at uint64) {
	s.settled = true
	s.settledAt = max(s.settledAt, at)
}

func (s *sessionConsumerSweep) termGained() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.owed, s.termList = true, nil
}

func (s *sessionConsumerSweep) termLost() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.owed, s.termList = false, nil
}

func (s *sessionConsumerSweep) termListed(listed map[string]*jetstream.ConsumerInfo) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.owed = false
	s.termList = listed
	s.settleLocked(s.arms)
}

func (s *sessionConsumerSweep) termListFailed() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.owed = false
	s.armLocked()
}

func (s *sessionConsumerSweep) pass(ctx context.Context) {
	trusted := s.trusted()
	if !trusted || s.delivery.grantRefused() {
		s.mu.Lock()
		if !trusted || s.termList != nil {
			s.armLocked()
		}
		s.termList = nil
		s.mu.Unlock()
		return
	}
	s.mu.Lock()
	if s.owed {
		s.mu.Unlock()
		return
	}
	list, armedAt, listed := s.pendingLocked() || s.delivery.consumers.Fresh(), s.arms, s.termList
	s.termList = nil
	s.mu.Unlock()
	if !list && listed == nil {
		return
	}
	started := time.Now()
	fromTerm := !list
	var sets map[string][]*jetstream.ConsumerInfo
	complete := true
	if list {
		listCtx, cancel := clock.WithShownTimeout(s.delivery.clk(), ctx, sessionConsumerCallTimeout)
		var err error
		sets, complete, err = s.delivery.consumers.SessionConsumerSets(listCtx)
		for bus.Reconnected(listCtx, err) {
			sets, complete, err = s.delivery.consumers.SessionConsumerSets(listCtx)
		}
		cancel()
		if err != nil {
			if ctx.Err() == nil && !s.delivery.grantRefusal("list the session consumers", "", err) {
				s.logger.LogEvent(slog.LevelWarn, "session consumer sweep could not list the session consumers",
					slog.String("error", err.Error()))
			}
			return
		}
		listed = bus.NewestOfEach(sets)
		if complete {
			s.endReplay(ctx, sets)
		}
	}
	gone, tried, deleted, retried, left := 0, 0, 0, 0, 0
	for sessionID, info := range listed {
		if ctx.Err() != nil {
			return
		}
		if _, state := s.sessions.Lookup(sessionID); state != session.Gone {
			continue
		}
		gone++
		if tried >= sessionConsumerSweepCap {
			left++
			continue
		}
		tried++
		if fromTerm {
			info = nil
		}
		switch s.delivery.tryDelete(ctx, s.deps, sessionID, info, s.relays.termContext) {
		case consumerDeleted:
			deleted++
		case consumerFailed:
			retried++
		default:
			left++
		}
	}
	s.mu.Lock()
	if left > 0 || !complete {
		s.armLocked()
	} else {
		s.settleLocked(armedAt)
	}
	s.mu.Unlock()
	if len(listed) == 0 {
		return
	}
	attrs := []slog.Attr{
		slog.Int("listed", len(listed)),
		slog.Bool("term_list", fromTerm),
		slog.Int("gone", gone),
		slog.Int("deleted", deleted),
		slog.Int("retried_by_name", retried),
		slog.Int("left_gone", left),
		slog.Int("left", len(listed)-deleted),
		slog.Int64("took_ms", time.Since(started).Milliseconds()),
	}
	if s.delivery.consumers.Fresh() {
		attrs = append(attrs, slog.Int("retired_deleted", s.cleanRetired(ctx, sets, sessionConsumerSweepCap-tried)))
	}
	s.logger.Info("session consumer sweep pass", attrs...)
}

func (s *sessionConsumerSweep) cleanRetired(ctx context.Context, sets map[string][]*jetstream.ConsumerInfo, limit int) int {
	deleted := 0
	for sessionID, set := range sets {
		if limit <= 0 || ctx.Err() != nil {
			break
		}
		if len(set) < 2 {
			continue
		}
		termCtx, stop, current := s.relays.termContext(ctx)
		if !current {
			break
		}
		limit--
		callCtx, cancel := context.WithTimeout(termCtx, sessionConsumerCallTimeout)
		n, err := s.delivery.consumers.CleanRetired(callCtx, sessionID)
		cancel()
		stop()
		if err != nil {
			s.logger.Warn("session consumer sweep could not delete a session's retired consumers",
				slog.String("session_id", sessionID), slog.String("error", err.Error()))
		}
		deleted += n
	}
	return deleted
}

func (s *sessionConsumerSweep) endReplay(ctx context.Context, sets map[string][]*jetstream.ConsumerInfo) {
	held := map[string]bool{}
	for _, set := range sets {
		for _, info := range set {
			held[info.Name] = true
		}
	}
	callCtx, cancel := context.WithTimeout(ctx, sessionConsumerCallTimeout)
	defer cancel()
	if err := s.delivery.consumers.EndReplay(callCtx, func(name string) bool { return held[name] }); err != nil {
		s.logger.Warn("session consumer sweep could not read or end the selection bucket's replay mode", slog.String("error", err.Error()))
	}
}

func (s *sessionConsumerSweep) trusted() bool {
	if s.delivery == nil || s.delivery.consumers == nil {
		return false
	}
	if s.relays == nil || !s.relays.owned.Load() {
		return false
	}
	if !s.sessions.CacheReady() || s.sessions.NeedsRead() {
		return false
	}
	return s.sessions.Servable() == nil
}
