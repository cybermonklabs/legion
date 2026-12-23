package main

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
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

// start starts a term's loops under ctx, which the term's end cancels, and returns a channel per
// loop that closes once it has returned.
//
// The interest reaper cross-references envoy_sessions with envoy_interests (permanent) to stop the
// rows of gone sessions, each once more than store.InterestReapGrace plus store.InterestRefreshAge
// (15 minutes) has passed since the later of its last write and its session's last heartbeat
// (sessionLastHeartbeat), keeping its subscriptions for the next registration. It deletes rows
// with nothing to keep and rows past the session's life (store.StoppedInterestRetention plus
// store.InterestRefreshAge). The role-claim reaper ends the claims of holders whose sessions are
// gone.
//
// The live window is what the role claim reaper weighs a claim against twice, because the two
// grants it makes are both that long. A claim the bucket held before the machine's service start
// gets one live window from that start to register again, not one bucket maximum age. The window
// is what makes a session live to every other reader; a maximum age raised past the gone horizon
// would hold a dead holder's claim after the reaper found it gone. A claim the hand-back marked
// takes none of that grace: no registration renews it, so the grace could only hold the role past
// its renewal's window. Every claim, restored or not, is kept while its own holder answered for it
// inside one live window, so a holder that goes on renewing its claim keeps its role even where
// the session id it registered under has left the bucket - which is what a second process that
// resumes that id and then deregisters it leaves behind (store.Registry.ReapRoleClaims).
//
// The role claim reaper runs at its own period and not the session reaper's: what it waits for is
// what that reaper decides, but a pass of it is what takes a gone holder's role away, and an
// operator who shortens the session reaper's period to settle the bucket's maximum age sooner is
// not asking for that (the two defaults say why). Each pass is judged against this listener's own
// live window, not counted, so the period moves when a gone holder's role is freed and nothing
// else.
func (h *holderLoops) start(ctx context.Context) []<-chan struct{} {
	d := h.deps
	done := []<-chan struct{}{
		d.registry.StartReaper(ctx, func(sessionID string) (bool, error) { return sessionMayBeLive(clock.Real(), d.sessions, sessionID) }, sessionLastHeartbeat(ctx, d.sessions), 5*time.Minute, store.InterestReapGrace),
		d.registry.StartRoleClaimReaper(ctx, func(sessionID string) bool { return roleHolderMayBeLive(h.logger, clock.Real(), d.sessions, sessionID) }, h.roleClaimReapInterval, h.sessionLive, h.sessionLive),
		d.sessions.StartSessionReaper(ctx, h.sessionReapInterval, session.SessionReaper{
			Client:              d.client,
			Reaped:              h.sessionsReaped,
			StoredAfterLastSeen: h.storedAfterLastSeen,
			Known:               d.known,
			KnownWrites:         d.checkCounters.KnownSessionReapWrites,
			DeleteConsumer:      d.consumers.deleteReaped(d, h.relays.termContext),
		}),
		d.registry.StartInterestMarkerCollector(ctx, d.client.JS, 5*time.Minute),
		startKeptRoleSweep(ctx, keptSweepConfig(*d.delivery, h.relays), roleWakeInterval,
			sweepPhase(sweepPhaseSeed("kept role sweep"), roleWakeInterval)),
		startSessionConsumerSweep(ctx, clock.Real(), d.consumers, d, h.sweep, d.sessions,
			h.sessionConsumerSweepInterval, sweepPhase(sweepPhaseSeed("session consumer sweep"), h.sessionConsumerSweepInterval)),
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
