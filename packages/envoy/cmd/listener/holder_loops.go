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

// holderLoops are the loops only the machine's deliverer runs. Each receive term of this pod runs
// them from the moment it receives the durable until it stops, having lost or released the lease
// (durableReceiver.receive); a standby runs none. Each loop that lists a bucket does so through
// watchers whose consumers nats.go creates and deletes, so the end of receiving waits for a pass in
// flight, and the shutdown ends receiving before it drains NATS. main builds them from the
// listener's deps once those are whole, and hands them to the receiver as it starts
// (durableReceiver.Start).
//
// Relay ownership is no loop of a term's: the receive term itself sets and clears it
// (durableReceiver.begin and durableReceiver.end, sessionRelays.setOwned), so among the pods of
// one machine id only the one receiving relays its sessions' consumers.
type holderLoops struct {
	deps  *listenerDeps
	sweep *sessionConsumerSweep
	// relays holds the receive term and the lease's loss deadline that the session reaper's
	// consumer deletes and the kept-role sweep's copy and record writes are held to
	// (sessionRelays.termContext).
	relays    *sessionRelays
	logger    *logging.Logger
	machineID string
	// sessionLive is the session registry's live window (session.SessionRegistry.Windows), which
	// the role claim reaper weighs a standing claim's renewal against.
	sessionLive time.Duration
	// The periods of the session reaper, the role claim reaper and the session consumer sweep
	// (ENVOY_SESSION_REAP_INTERVAL, ENVOY_ROLE_CLAIM_REAP_INTERVAL,
	// ENVOY_SESSION_CONSUMER_SWEEP_INTERVAL).
	sessionReapInterval          time.Duration
	roleClaimReapInterval        time.Duration
	sessionConsumerSweepInterval time.Duration
	// sessionsReaped and storedAfterLastSeen are the session reaper's counters
	// (session.SessionReaper).
	sessionsReaped      *metrics.Counter
	storedAfterLastSeen *metrics.Counter
	// publisher, ciDebounce and ciLegacyHeld are the CI summary loop's (cistore.StartSummaryLoop).
	publisher    cistore.Publisher
	ciDebounce   time.Duration
	ciLegacyHeld *metrics.Gauge
	// Only the receive loop advances these waits, one term at a time.
	summaryDone    <-chan struct{}
	mergeState     *mergeStateReadiness
	mergeStateDone <-chan struct{}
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
		// The session reaper is the one loop that deletes a session's record, and the one place
		// the bucket's maximum age is settled while the listener runs (session.ReapSessions). It
		// runs here, on the lease holder alone, as every other reaper of this machine does: a pass
		// deletes each record at the revision it judged it on and writes the same maximum age
		// every pod would write, so two pods running it would be safe, but each pass also walks
		// the stream for every record it reaps, and one pass per machine is what that is worth.
		d.sessions.StartSessionReaper(ctx, h.sessionReapInterval, session.SessionReaper{
			Client:              d.client,
			Reaped:              h.sessionsReaped,
			StoredAfterLastSeen: h.storedAfterLastSeen,
			Known:               d.known,
			KnownWrites:         d.checkCounters.KnownSessionReapWrites,
			// The pass runs in a loop of its own, and the delete confirms the session is gone
			// against the leader of the session bucket's stream before it removes anything, so a
			// session that registered between the pass's decision and its delete keeps the
			// consumer that registration was answered with; one that registered on another
			// listener between that read and the delete is given its consumer back, at the floor
			// the delete recorded, from the record and the interest row the bucket then holds
			// (sessionDelivery.deleteConsumer, repairRegistered). The delete is held to this receive
			// term and to the lease's loss deadline (the relays' term, sessionRelays.termContext),
			// so a pass that reaches it once the lease has stepped down or another pod may hold it
			// sends nothing. That body logs whatever became of the consumer and answers no error,
			// which is why the field carries none: the pass deletes the records behind this one
			// either way, and the reaper's own log line would say no more than the delete's.
			DeleteConsumer: d.consumers.deleteReaped(d, h.relays.termContext),
		}),
		// The collector removes the interest bucket's delete markers, which the reaper leaves one
		// of per row it deletes, on a key that is often never reused and whose marker nothing else
		// removes, so every restart's cache warm-up replays them before it serves. Its first pass
		// runs as receiving starts, off the readiness path; then on the reapers' cadence. The
		// purge is idempotent. The JetStream context comes from the client at each pass, since a
		// replaced connection reassigns it.
		d.registry.StartInterestMarkerCollector(ctx, d.client.JS, 5*time.Minute),
		// The sweep walks the kept role lanes on the stream. A handover of a role's kept lane runs
		// in a goroutine of the pod that started it, and only a claim the claim route grants, that
		// route's refresh of a claimant that was not live, a keep or a registration that makes a
		// holder live again starts one, so a pod restarted or replaced mid-handover leaves the
		// copies behind its cursor for one of those, which seldom comes inside a copy's keep
		// window: a live holder claims no second time and its heartbeats start none. A role nobody
		// holds is handed nothing at all, and its copies must still end at the end of their
		// windows, with a dead letter to the sender or an expiry notice to Dispatch if the copy is
		// owed one, while the copies still young wake the role again. This is the backstop over
		// them, on the reapers' cadence, with its first pass inside the term's first interval, at
		// the phase its pod name gives it (sweepPhaseSeed), so the shared listeners' passes stay
		// apart however their restarts and terms line up. The lanes and their cursors are the
		// stream's, so the pod receiving the durable sweeps for the machine and its standby runs
		// no pass of its own; whichever pod a claim, a keep or a registration reaches still starts
		// that role's handover itself. Each pass walks the kept copies from where its last
		// completed pass left off, about the last hour for default keeps, and reads the head of
		// each lane it finds there; the first pass of each receive term's loop walks every kept
		// copy the stream holds (startKeptRoleSweep, role_keep_sweep.go). Its cadence is the
		// interval the repeated wake report is named by (roleWakeInterval). It also runs the
		// passes of every takeover record that is not finished (handOverSweptRole,
		// runTakeoverPasses), on a listener whose NATS user holds the session consumers' calls
		// (passRecords), each copy and record write of them held to this receive term and to the
		// lease's loss deadline, so none is sent once the lease has stepped down or another pod may
		// hold it (keptSweepConfig, takeoverWriteContext). An edge listener runs none, since its
		// grant writes no kept lane: the shared listeners' sweeps hand over the lanes of roles held
		// at the edge too.
		startKeptRoleSweep(ctx, keptSweepConfig(*d.delivery, h.relays), roleWakeInterval,
			sweepPhase(sweepPhaseSeed("kept role sweep"), roleWakeInterval)),
		// The session consumer sweep frees the slot every session consumer whose session ended
		// without deregistering holds, and its loop retries by name the deletes that failed
		// (retryFailedDeletes). The sweep and retry-by-name loop run under this receive term's
		// context. The first pass shares the relays' startup list; later fixed-mode lists need a
		// lapse or unfinished pass, while fresh mode also lists to retire consumer names and end
		// replay. Failed deletes are retried by name without another list. A standby runs none of
		// these calls. Losing the term cancels this context before relay ownership ends
		// (receive.go, stopLoops then end). The lease ends the term a moment before that context
		// ends, so each delete is held to the relays' term and to the lease's loss deadline
		// besides, and one reached once the lease has stepped down or another pod may hold it sends
		// nothing (sessionDelivery.tryDelete, sessionConsumerSweep.cleanRetired).
		startSessionConsumerSweep(ctx, clock.Real(), d.consumers, d, h.sweep, d.sessions,
			h.sessionConsumerSweepInterval, sweepPhase(sweepPhaseSeed("session consumer sweep"), h.sessionConsumerSweepInterval)),
	}
	// An edge listener reads its projects' repositories again every edgeRepositoryRefresh and
	// removes the interests of a repository that left them (runEdgeRepositories). It lists and
	// writes the interest bucket, so it runs with the reapers, under this receive term, which is
	// also the term whose relays hold each GitHub frame to a fresh answer
	// (sessionRelays.edgeWithholds). An edge listener opens no lease, so its one pod receives
	// whenever it receives at all.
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
	// The CI summary loop, on a listener that opened the CI store, emits one pr.<n>.checks event
	// once a commit's checks settle, for every commit of a pull request, its head or not; new runs
	// re-arm settlement. The debounce window is ENVOY_CI_DEBOUNCE (default 5s). The loop runs a
	// pass only on a tick (listenerCISummaryTick, one second) by which a cached record changed or
	// fell due. It publishes through the same publisher the webhook routes do: a settlement is a
	// GitHub envelope like any other, and a subscriber of a renamed repository's former name waits
	// on its checks as much as on its comments.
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

// An operation in flight can outlast the term's shutdown wait. Do not let the next
// term use the same process-local scanner until that operation returns.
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
