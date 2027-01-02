package main

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
)

type consumerDelete uint8

const (
	consumerDeleted consumerDelete = iota
	consumerHeld
	consumerUnread
	consumerFailed
	consumerRefused
	consumerNotTried
)

type failedDeletes struct {
	mu   sync.Mutex
	ids  map[string]struct{}
	owed map[string]uint64
}

func (f *failedDeletes) keep(sessionID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ids == nil {
		f.ids = map[string]struct{}{}
	}
	f.ids[sessionID] = struct{}{}
}

func (f *failedDeletes) forget(sessionID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.ids, sessionID)
	delete(f.owed, sessionID)
}

func (f *failedDeletes) keepOwed(sessionID string, owed uint64) {
	if owed == 0 {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.owed == nil {
		f.owed = map[string]uint64{}
	}
	f.owed[sessionID] = owed
}

func (f *failedDeletes) forgetOwed(sessionID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.owed, sessionID)
}

func (f *failedDeletes) owedOf(sessionID string) uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.owed[sessionID]
}

func (f *failedDeletes) take(n int) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.ids) == 0 {
		return nil
	}
	taken := make([]string, 0, min(n, len(f.ids)))
	for sessionID := range f.ids {
		if len(taken) == n {
			break
		}
		taken = append(taken, sessionID)
		delete(f.ids, sessionID)
	}
	return taken
}

func (m *sessionDelivery) retryFailedDeletes(ctx context.Context, d *listenerDeps, term termFence) {
	if m == nil || m.consumers == nil || m.grantRefused() {
		return
	}
	names := m.failed.take(sessionConsumerSweepCap)
	defer m.looks.keepThroughDelete(names...)()
	for i, sessionID := range names {
		if ctx.Err() != nil || m.tryDelete(ctx, d, sessionID, nil, term) == consumerNotTried {
			for _, left := range names[i:] {
				m.failed.keep(left)
			}
			return
		}
	}
}

func (m *sessionDelivery) keepObserved(sessionID string) {
	if m == nil || m.consumers == nil || m.grantRefused() || !m.consumerGrantHeld() {
		return
	}
	m.failed.keep(sessionID)
}

func (m *sessionDelivery) awaitDeletes(ctx context.Context) {
	if m == nil {
		return
	}
	m.deleteMu.Lock()
	m.deletesOff = true
	m.deleteMu.Unlock()
	if !m.deletes.wait(ctx) {
		m.logger.Warn("a session consumer delete was still running at shutdown; another listener's sweep deletes by name a consumer it did not delete, or the server's inactive threshold removes it")
	}
}

func (m *sessionDelivery) deleteAfterAnswer(ctx context.Context, d *listenerDeps, sessionID string) {
	if m == nil || m.consumers == nil {
		return
	}
	m.deleteMu.Lock()
	if m.deletesOff {
		m.deleteMu.Unlock()
		m.logger.Warn("session consumer delete not started: the listener is stopping; another listener's sweep deletes that consumer by name, or the server's inactive threshold removes it",
			slog.String("session_id", sessionID))
		return
	}
	m.deletes.Add()
	m.deleteMu.Unlock()
	go func() {
		defer m.deletes.Done()
		m.deleteConsumer(ctx, d, sessionID, nil, nil)
	}()
}

func (m *sessionDelivery) deleteReaped(d *listenerDeps, term termFence) func(context.Context, string) {
	return func(ctx context.Context, sessionID string) {
		m.deleteConsumer(ctx, d, sessionID, nil, term)
	}
}

// deleteConsumer removes sessionID's consumer once the session's registration is gone, so the
// consumer holds a slot of the stream's consumer cap no longer rather than waiting out the
// server's inactivity threshold (inactiveThresholdFor, main.go). listed is the consumer's info
// when the caller holds it already and nil where reading it is the bus call's to do
// (bus.SessionConsumers.Delete); which caller holds one is this file's header. It reports whether
// the consumer is gone (tryDelete answers what else became of it); a failure is logged, not
// returned, since the deregistration that asked for it answers the same either way. A delete
// whose read of the session's record did not answer, or whose delete call failed, keeps the
// consumer's name for a retry by name with no list in the holder-owned sweep loop
// (failedDeletes, retryFailedDeletes).
//
// A delete that brought no answer can still have been made, and the retry then finds no consumer.
// So what the consumer owed its session is kept with the name, and the retry that finds none counts
// it as expired, once. A retry that finds the session registered again counts nothing: the session
// resumes at the floor the delete recorded and gets those messages.
//
// Under the session's lock the bucket is read again (listenerDeps.sessions), and only
// nats.ErrKeyNotFound - no record for the session at all - lets the delete through. A record
// that stands keeps the consumer: the registration behind it is live and that consumer is what
// delivers to it. A read that did not answer keeps it too, and its name for the retry, and is
// logged as a warning: a reaped or deregistered session whose consumer stands for that reason
// has no other line anywhere, where a record the bucket does hold is the ordinary outcome of
// a pass of the sweep and is logged below it.
//
// That read and the lock together are what order this delete against a registration of this
// listener's, and neither half carries it alone. The lock: the subscribe path holds it from its
// consumer call through the write of its entry (register, api.go), so a registration in flight
// is either not started here, or finished by the time this reads. The read: it is the leader
// of the session bucket's stream that answers it (session.SessionRegistry.RefreshNewestFromLeader),
// not the direct get session.SessionRegistry.Refresh makes,
// because on a replicated bucket a direct get is answered by whichever copy is near enough to
// current, and a copy that has not applied the registration's own write answers not found for a
// session that is live. Without both halves a clean stop answered session.EntryDeleted on the
// entry a relaunch replaced would take the live relaunch's consumer, and its relay would pause on
// bus.ErrSessionConsumerNotFound until the session registered again.
//
// Against anything outside this process the lock settles nothing, and the bucket read is what
// narrows the rest: a second listener task - a rolling deploy's other task, or the one a
// heartbeat races to - can register the session and create the consumer again between this read
// and this delete, and the repair below, not this lock, is what gives that session its consumer
// back. Inside the process the lock orders the delete against this listener's own consumer
// calls for the session: a registration's create or filter update, an unsubscribe's update, and
// a relay restart, which the lock keeps whole (locks). A restart already past its wanted check
// on another goroutine finds the consumer missing with no pending start, the delete having
// dropped it, and ends in bus.ErrSessionConsumerNotFound, which pauses its relay rather than
// creating anything, unless the session's resume record carries a restart's mark, from which it
// makes the consumer again (bus.SessionConsumers.RestartAtFloor); that restart then reads the
// session's row again under the lock, and the holder's sweep removes a consumer no row wants.
//
// The floor the repair uses is the floor the delete recorded, and it is one value because one
// call records it and answers it (bus.SessionConsumers.Delete): the consumer it was read from
// is gone, so nothing moves that floor again, and the consumer that comes back comes back where
// the session's own resume record says it stopped. The floor counts only for a record that names
// the consumer it was read from (registeredTarget): this delete goes by name, so it can take a
// consumer that a registration on another listener created after that read, at a start at or below
// the floor, and that session is owed what it asked for again. A delete that recorded nothing - a
// session id that names no consumer, a consumer the stream no longer held with neither a pending
// start nor a restart's mark behind it - answers 0, and the repair then starts at the start the
// session's record names alone, which is that session's own answer and never above its floor
// (registeredTarget).
//
// A delete that went through reads the session's record again from the bucket and gives the
// consumer back to a session whose record is there (repairRegistered), at that floor. Every
// delete of a consumer follows the delete of that session's record, so a record that is there
// again was written by a registration that landed between the read above and this delete - on
// another listener, whose registration this process's lock does not order - and that
// registration was answered 200 with consumer delivery. Without that repair such a session
// holds no consumer until its next heartbeat, and a consumer is the one thing a session is
// delivered through. d is the listener's stores that read and the create after it go through,
// which the caller holds, as refollow's caller holds them.
//
// The repair is this side of the invariant a session answered 200 with consumer delivery holds
// a consumer, whatever delete raced it, on whatever listener. The other side is the
// registration's own read of the consumer, made once it has written that entry
// (confirmRegistered). The two meet in the bucket and not in the lock, which orders only the
// calls of this process: whichever of the two acts last reads what the other wrote and repairs.
// A delete whose record read comes after the registration's entry write finds that entry, keeps
// the consumer and deletes nothing; one whose read comes before it deletes and restores
// nothing, and the registration's own read, which is after that entry write and so after this
// delete took the consumer, finds the consumer gone and creates it again itself.
//
// A repair that created the consumer again created it at a new start, and the listener that
// answers the session's heartbeats, which may be another, hears of that only where a pull of its
// relay meets the delete; so this delete then writes the session's entry back unchanged
// (rewriteAfterDelete), which sends that listener to the full path through the revision it
// compares. The rest of the repair's ends that leave the consumer other than that listener last
// saw it ask for the same rewrite themselves (repairRegistered).
//
// One budget on the delivery's clock covers the record read, the delete and the resume record it
// writes first, the record read and create that may follow them, and that rewrite. A record read, a delete or a
// repair whose connection was lost (bus.ErrRequestLostWithConnection) is made again once the
// connection is back, inside that budget, with the session's lock released while it waits
// (relockAfterReconnect), so a registration or a relay restart of the session is not held behind
// the outage.
//
// term is the fence of the relays' receive term (sessionRelays.termContext) that holds a delete
// made by a loop that runs on the pod holding the machine's lease alone (holderLoops,
// holder_loops.go): the sweep's pass, the session reaper's and the retry by name's. The
// deregistration's is nil, since every pod answers one and no term elects it, and so is the edge
// listener's retry by name (retryFailedDeletes). Just before the delete the term is checked, as a
// relay's restart checks it just before its RestartAtFloor, and the delete is sent on a context
// held to the term (termContext's doc has the rule). The lease ends a term a moment before the
// receive loop hears it and cancels the context those loops run under, and a delete sent in that
// moment, or once another pod may hold the lease, races that pod's own calls for the session's
// consumer: a create its registration made before writing the session's entry, which this
// delete's read of the bucket cannot see, and its relay's restart and pull. A term that is over
// deletes nothing and leaves the consumer to the sweep of the pod holding the lease next. A call
// already sent when the context ends can still land, which termContext's doc bounds. The repair
// after a delete that went through runs on the delete's own budget and not the term's: it is the
// registration's act (confirmRegistered), which every pod makes, and it creates a consumer only
// for a session the bucket holds a record of.
//
// A listener whose NATS user may not manage session consumers deletes nothing while its refusal
// episode stands (grantRefused): the delete would be refused, and the episode's one warning has
// been logged already. Such a delete, and one the server refuses, keeps no name (failedDeletes).
func (m *sessionDelivery) deleteConsumer(ctx context.Context, d *listenerDeps, sessionID string, listed *jetstream.ConsumerInfo, term termFence) bool {
	return m.tryDelete(ctx, d, sessionID, listed, term) == consumerDeleted
}

func (m *sessionDelivery) tryDelete(ctx context.Context, d *listenerDeps, sessionID string, listed *jetstream.ConsumerInfo, term termFence) consumerDelete {
	if m == nil || m.consumers == nil || m.grantRefused() {
		return consumerNotTried
	}
	defer m.looks.keepThroughDelete(sessionID)()
	unlock := m.locks.lock(sessionID)
	defer func() { unlock() }()
	ctx, cancel := clock.WithShownTimeout(m.clk(), ctx, sessionConsumerCallTimeout)
	defer cancel()
	locked := bus.WithLockHeld(ctx)
	evidence := m.expiryRelays().watchStop(sessionID)
	defer func() {
		evidence.release()
		m.settleLateAnswers(locked, sessionID, evidence)
	}()
	m.awaitCreate(ctx, sessionID)
	for {
		_, absent, err := d.sessions.RefreshNewestFromLeader(locked, sessionID)
		registered := err == nil
		if errors.Is(err, nats.ErrKeyNotFound) {
			m.forgetCreateFailure(sessionID)
			if m.beforeConsumerDelete != nil {
				m.beforeConsumerDelete(sessionID)
			}
			registered, err = m.keepSettledPosition(locked, d.sessions.RefreshFromLeader, sessionID, evidence)
		}
		switch {
		case registered:
			m.logger.LogEvent(slog.LevelDebug, "session consumer kept: the session bucket holds a registration for it",
				slog.String("session_id", sessionID))
			m.failed.forget(sessionID)
			return consumerHeld
		case m.relockAfterReconnect(ctx, sessionID, &unlock, err):
			continue
		case err != nil:
			m.logger.Warn("session consumer kept: the session's record could not be read",
				slog.String("session_id", sessionID), slog.String("error", err.Error()))
			m.failed.keep(sessionID)
			return consumerUnread
		}
		if m.looks.remembers(sessionID) {
			listed = nil
		}
		deleteCtx, stopTerm, current := term.hold(locked)
		if !current {
			m.logger.Info("session consumer kept: this pod's receive term is over, or another pod may hold the machine's lease; the sweep of the pod holding it next deletes the consumer",
				slog.String("session_id", sessionID))
			return consumerNotTried
		}
		deleted, answered, err := m.consumers.DeleteAnswered(deleteCtx, sessionID, listed)
		m.looks.look(sessionID, consumerLook{by: lookDelete, steps: deleted.Steps})
		cutOff := cutByTerm(err, deleteCtx, ctx)
		stopTerm()
		m.settleLateAnswers(locked, sessionID, evidence)
		switch {
		case deleted.Deleted:
			m.outcomes.expired(sessionID, expirySessionGone, deleted.Owed)
			endedByLapse(sessionID, absent)
		case err != nil:
			m.failed.keepOwed(sessionID, deleted.Owed)
		default:
			m.outcomes.expired(sessionID, expirySessionGone, m.failed.owedOf(sessionID))
		}
		if cutOff {
			m.logger.Info("session consumer delete cut off: this pod's receive term ended, or another pod may hold the machine's lease, before the delete was over; a call it had already sent can still land",
				slog.String("session_id", sessionID), slog.String("error", err.Error()))
			m.failed.keep(sessionID)
			return consumerFailed
		}
		if m.relockAfterReconnect(ctx, sessionID, &unlock, err) {
			continue
		}
		if err != nil {
			if m.grantRefusal("delete a session consumer", sessionID, err) {
				m.failed.forget(sessionID)
				return consumerRefused
			}
			m.logger.Warn("session consumer delete failed", slog.String("session_id", sessionID), slog.String("error", err.Error()))
			m.failed.keep(sessionID)
			return consumerFailed
		}
		m.failed.forget(sessionID)
		if answered {
			m.granted()
		}
		if m.beforeDeleteRepair != nil {
			m.beforeDeleteRepair(sessionID)
		}
		created := false
		for {
			repair := m.repairRegistered(locked, d, sessionID, repairFloor{seq: deleted.Floor, created: deleted.CreatedAt}, repairAfterDelete)
			created = created || repair.created
			if repair.gone {
				m.looks.forget(sessionID)
			}
			if !m.relockAfterReconnect(ctx, sessionID, &unlock, repair.lost) {
				break
			}
		}
		if m.afterDeleteRepairFence != nil {
			m.afterDeleteRepairFence(sessionID)
		}
		if created {
			m.rewriteAfterDelete(ctx, d, sessionID)
		}
		return consumerDeleted
	}
}

func endedByLapse(sessionID string, absent bool) {
	if absent {
		eventline.NewSessionEnd(sessionID, eventline.SessionEndLapsed).Write()
	}
}

type finishedDeletes struct {
	ctx        context.Context
	delivery   *sessionDelivery
	sessions   *session.SessionRegistry
	running    sync.WaitGroup
	beforeRead func(sessionID string)
}

func newFinishedDeletes(ctx context.Context, m *sessionDelivery, sessions *session.SessionRegistry) *finishedDeletes {
	return &finishedDeletes{ctx: ctx, delivery: m, sessions: sessions}
}

func (f *finishedDeletes) finished(sessionID string, owed uint64) {
	f.delivery.outcomes.expired(sessionID, expirySessionGone, owed)
	f.running.Add(1)
	go func() {
		defer f.running.Done()
		if f.beforeRead != nil {
			f.beforeRead(sessionID)
		}
		ctx, cancel := clock.WithShownTimeout(f.delivery.clk(), f.ctx, sessionConsumerCallTimeout)
		defer cancel()
		_, absent, err := f.sessions.RefreshNewestFromLeader(ctx, sessionID)
		endedByLapse(sessionID, absent && errors.Is(err, nats.ErrKeyNotFound))
	}()
}

func (m *sessionDelivery) rewriteAfterDelete(ctx context.Context, d *listenerDeps, sessionID string) {
	for ctx.Err() == nil {
		_, outcome, err := d.sessions.RewriteUnchanged(ctx, sessionID, m.checkCounters.SessionConsumerRepairRewrites)
		if outcome == session.RewriteLanded || outcome == session.RewriteEntryGone {
			return
		}
		logRewriteFailed(m.logger, sessionID, outcome, err)
		if errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, bus.ErrRequestLostWithConnection) {
			break
		}
	}
	m.rewrites.ask(sessionID)
}
