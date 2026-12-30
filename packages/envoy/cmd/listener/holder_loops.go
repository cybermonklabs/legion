package main

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
)

type holderLoops struct {
	deps                         *listenerDeps
	sweep                        *sessionConsumerSweep
	relays                       *sessionRelays
	logger                       *logging.Logger
	machineID                    string
	sessionLive                  time.Duration
	sessionReapInterval          time.Duration
	roleClaimReapInterval        time.Duration
	sessionConsumerSweepInterval time.Duration
	sessionsReaped               *metrics.Counter
	storedAfterLastSeen          *metrics.Counter
	publisher                    cistore.Publisher
	ciDebounce                   time.Duration
	ciLegacyHeld                 *metrics.Gauge
	summaryDone                  <-chan struct{}
	mergeState                   *mergeStateReadiness
	mergeStateDone               <-chan struct{}
}

func (h *holderLoops) observeSessionConsumerEnds(ctx context.Context) func() {
	if h == nil || h.sweep == nil {
		return func() {}
	}
	return h.sweep.observeEnds(ctx, h.deps.sessions)
}

func (h *holderLoops) start(ctx context.Context) []<-chan struct{} {
	d := h.deps
	done := []<-chan struct{}{
		d.registry.StartReaper(ctx, func(sessionID string) (bool, error) { return sessionMayBeLive(clock.Real(), d.sessions, sessionID) }, sessionLastHeartbeat(d.sessions), 5*time.Minute, store.InterestReapGrace),
		d.registry.StartRoleClaimReaper(ctx, func(sessionID string) bool { return roleHolderMayBeLive(h.logger, clock.Real(), d.sessions, sessionID) }, h.roleClaimReapInterval, h.sessionLive, h.sessionLive),
		d.sessions.StartSessionReaper(ctx, h.sessionReapInterval, session.SessionReaper{
			Client:              d.client,
			Reaped:              h.sessionsReaped,
			StoredAfterLastSeen: h.storedAfterLastSeen,
			Known:               d.known,
			KnownWrites:         d.checkCounters.KnownSessionReapWrites,
			DeleteConsumer: func(ctx context.Context, sessionID string) {
				d.consumers.deleteConsumer(ctx, d, sessionID, nil)
			},
		}),
		d.registry.StartInterestMarkerCollector(ctx, d.client.JS, 5*time.Minute),
		startKeptRoleSweep(ctx, *d.delivery, roleWakeInterval,
			sweepPhase(sweepPhaseSeed("kept role sweep"), roleWakeInterval)),
		startSessionConsumerSweep(ctx, clock.Real(), d.consumers, d, h.sweep,
			h.sessionConsumerSweepInterval, sweepPhase(sweepPhaseSeed("session consumer sweep"), h.sessionConsumerSweepInterval)),
	}
	if d.delivery.waiting.stores() {
		done = append(done, startWaitingHandOut(ctx, *d.delivery, h.relays))
	}
	if d.repositories != nil {
		edgeDone := make(chan struct{})
		go func() {
			defer close(edgeDone)
			ticker := time.NewTicker(edgeRepositoryRefresh)
			defer ticker.Stop()
			runEdgeRepositories(ctx, d, h.machineID, ticker.C)
		}()
		done = append(done, edgeDone)
	}
	if d.ciStore != nil {
		done = append(done, startHolderLoop(ctx, &h.summaryDone, func(ctx context.Context) {
			<-cistore.StartSummaryLoop(ctx, d.ciStore, h.publisher, h.ciDebounce, listenerCISummaryTick, h.ciLegacyHeld, h.logger)
		}))
	}
	if h.mergeState != nil {
		done = append(done, startHolderLoop(ctx, &h.mergeStateDone, func(ctx context.Context) {
			h.mergeState.run(ctx, h.logger.Slog())
		}))
	}
	return done
}

func startHolderLoop(ctx context.Context, previous *<-chan struct{}, run func(context.Context)) <-chan struct{} {
	last, done := *previous, make(chan struct{})
	*previous = done
	go func() {
		defer close(done)
		if last != nil {
			<-last
		}
		if ctx.Err() == nil {
			run(ctx)
		}
	}()
	return done
}
