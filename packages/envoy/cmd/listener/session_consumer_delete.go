// The delete of a session's consumer: the one body every delete this listener makes goes
// through (deleteConsumer, tryDelete), the rewrite of the session's entry after its repair created
// the consumer again (rewriteAfterDelete), the goroutine a deregistration hands its own delete to
// (deleteAfterAnswer), the shutdown's wait for those goroutines (awaitDeletes), and the names of
// the consumers the next interval deletes by name (failedDeletes, retryFailedDeletes). Two kinds
// of name are kept: one whose delete failed, on every listener (tryDelete), and, on a listener
// that runs the sweep's passes and has held the session consumers' grant, one whose session's
// record another listener deleted, as this listener's session copy observed (keepObserved). The
// fields that wait counts and holds off (deleteMu, deletes, deletesOff) and the names (failed)
// stay where the type they belong to is declared (sessionDelivery, session_delivery.go).
//
// Four callers reach the delete, and each gives it the consumer's info when it holds one:
//   - the deregistration, through deleteAfterAnswer, off the goroutine that answered the client
//     (deleteSessionHandler, api.go), holding no info;
//   - the sweep's pass over the stream's consumer list, which holds the info its own list answered
//     (sessionConsumerSweep.pass, session_consumer_sweep.go);
//   - the session reaper, for each record a pass deleted, holding no info
//     (session.SessionReaper.DeleteConsumer, wired in main.go);
//   - the retry by name of each name kept (retryFailedDeletes), holding no info.
//
// Each delete confirms under the session's lock that the session bucket holds no record of the
// session, records the consumer's resume floor and removes the consumer in one bus call
// (bus.SessionConsumers.Delete), and gives the consumer back at that floor to a session that
// registered meanwhile (repairRegistered, session_delivery.go). One whose delete the server
// accepted writes the session's end line, how lapsed, where that confirming read found no message
// at all for the session's key (tryDelete, endedByLapse). A delete that another consumer call
// finished, one an earlier delete left open, is decided the same way from a read of its own, made
// once that call's selection step has returned (finishedDeletes).

package main

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/session"
)

// consumerDelete is what one delete of a session's consumer came to (tryDelete).
type consumerDelete uint8

const (
	// consumerDeleted: the consumer is gone, by this delete or before it.
	consumerDeleted consumerDelete = iota
	// consumerHeld: the session bucket holds a record of the session, so the consumer is the
	// registration's and stands.
	consumerHeld
	// consumerUnread: the session's record could not be read from the bucket's leader, so the
	// consumer stands; its name is kept for the retry by name (failedDeletes).
	consumerUnread
	// consumerFailed: the delete call itself failed, so the consumer may stand; its name is kept
	// for the retry by name.
	consumerFailed
	// consumerRefused: the server refused the delete for want of a grant, which starts or extends
	// the refusal episode (sessionDelivery.grantRefusal); no name is kept.
	consumerRefused
	// consumerNotTried: no call was made, because the listener has no session-consumer
	// connection or a refusal episode stands (grantRefused); no name is kept.
	consumerNotTried
)

// failedDeletes is the session consumers the next interval deletes by name, by session id, and so
// by consumer name (bus.SessionConsumerName). It keeps two kinds. One is a consumer whose delete
// failed: a delete by the reaper, a clean stop, a sweep pass or the retry itself, on any listener,
// whose read of the session's record did not answer or whose delete call failed (tryDelete). The
// other, on a listener that runs the sweep's passes and has held the session consumers' grant, is
// the consumer of a session whose record's delete or purge this listener's session copy observed
// and did not make (keepObserved): the listener that made it may have deleted no consumer, as one
// whose user may not manage session consumers does not, and the record's end arms no list. Each
// interval of the sweep's loop deletes those names (retryFailedDeletes), with no list of the
// stream's consumers, on every listener, the edge included, which runs no sweep pass and keeps
// names of the first kind alone: a consumer no delete reached would otherwise wait for the
// server's inactive threshold, which records no resume floor. A delete the server refused for
// want of a grant keeps no name. An observed delete keeps one only on a listener that has shown it
// holds the grant, by a session consumer call the server answered (consumerGrantHeld), and not while a
// refusal episode stands (grantRefused). A listener whose user may not manage session consumers,
// Dispatch's or a host's, observes every record delete of the fleet, and its retry drops at most
// one name each episode, since the server refuses the first try and the episode that refusal
// starts stops the rest: the names it kept would grow for the life of the process. The listeners
// that hold the grant try those consumers.
type failedDeletes struct {
	mu  sync.Mutex
	ids map[string]struct{}
}

// keep keeps sessionID's name for the next interval's retry.
func (f *failedDeletes) keep(sessionID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ids == nil {
		f.ids = map[string]struct{}{}
	}
	f.ids[sessionID] = struct{}{}
}

// forget drops sessionID's name: its consumer is gone, or a record of the session stands behind
// it, or the server refused its delete for want of a grant.
func (f *failedDeletes) forget(sessionID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.ids, sessionID)
}

// take removes and returns at most n of the names kept, nil when none is.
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

// retryFailedDeletes deletes, by name, the consumer of each session whose name was kept since the
// last interval (failedDeletes) - one whose delete failed, and one whose record another listener
// deleted (keepObserved) - at most sessionConsumerSweepCap of them, as a pass deletes at most that
// many, through the same delete every caller makes (tryDelete): under the session's lock, after
// the bucket's leader confirms it holds no record of the session, recording the consumer's resume
// floor and giving the consumer back to a session that registered meanwhile. It lists nothing. A
// name whose delete fails again is kept again. One whose session's record now stands is dropped,
// since that consumer is the registration's, and so is one whose consumer is gone already, which
// the bus delete answers deleted with no error (bus.SessionConsumers.Delete): an observed delete
// whose own listener deleted the consumer costs one try and no more. Every listener runs it at
// each interval of the sweep's loop (startSessionConsumerSweep), the edge included.
//
// While a refusal episode stands it makes no call and keeps every name, as the pass does
// (grantRefused). A delete the server refuses drops that name and starts the episode, and the
// names this run has not reached yet are kept for the next interval.
func (m *sessionDelivery) retryFailedDeletes(ctx context.Context, d *listenerDeps) {
	if m == nil || m.consumers == nil || m.grantRefused() {
		return
	}
	names := m.failed.take(sessionConsumerSweepCap)
	for i, sessionID := range names {
		if ctx.Err() != nil || m.tryDelete(ctx, d, sessionID, nil) == consumerNotTried {
			// The ones not tried, this one among them, wait for the next interval.
			for _, left := range names[i:] {
				m.failed.keep(left)
			}
			return
		}
	}
}

// keepObserved keeps sessionID's name for the next interval's retry by name (failedDeletes,
// retryFailedDeletes): this listener's session copy observed a delete or purge of the session's
// record that this listener did not make (session.SessionRegistry.OnDelete). The listener that
// made it may have deleted no consumer - one whose user may not manage session consumers has that
// delete refused, which keeps no name - and the record's end arms no list of the sweep, so without
// this the consumer would wait out the server's inactive threshold and go with no resume floor.
// A listener that runs the sweep's passes hooks it (startSessionConsumerSweep). It keeps a name
// only once the server has answered a session consumer call (consumerGrantHeld), and not
// while a refusal episode stands (grantRefused), as failedDeletes says: a listener with no
// session-consumer connection, or whose user may not manage session consumers, keeps none.
func (m *sessionDelivery) keepObserved(sessionID string) {
	if m == nil || m.consumers == nil || m.grantRefused() || !m.consumerGrantHeld() {
		return
	}
	m.failed.keep(sessionID)
}

// awaitDeletes stops starting consumer deletes off a handler's goroutine and waits, within ctx,
// for those already running (deleteAfterAnswer). The shutdown calls it once the HTTP server has
// stopped and before it drains the session-consumer connection those deletes run on, so a
// deregistration that answered a moment before the stop still frees its session's slot of the
// stream's consumer cap. A delete still running when ctx ends is left where it is and said so:
// the connection's drain ends it, and nothing on this listener reaches again a consumer it did not
// delete, since the name a failed delete keeps (failedDeletes) ends with this process. The
// deregistration deleted the session's record already, so a listener that runs the sweep's passes
// and holds the session consumers' grant observed that delete and deletes the consumer by name at
// its next interval (keepObserved, retryFailedDeletes), and the server's inactive threshold
// removes it where no such listener runs.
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

// deleteAfterAnswer deletes sessionID's consumer (deleteConsumer) off the goroutine that asked
// for it, so a deregistration answers its caller first: a handler holds its written response
// until it returns, and this work waits on the session's lock with no bound of its own and then
// makes the bucket read that confirms the session is gone, the delete, which records the
// consumer's resume floor, and the repair's own calls, which together can outlast the attempt
// the client gave the request (LISTENER_CALL_TIMEOUT_MS, 5 s) after a KV delete that may already
// have spent sendRequestBudget. ctx is the caller's context with its cancellation dropped
// (context.WithoutCancel), since the registration is gone whatever the caller does next.
//
// The shutdown waits for every delete started here before it drains the connection they run on
// (awaitDeletes). One that is not started because the listener is stopping is logged rather
// than lost silently: nothing on this listener reaches that consumer again. The registration's
// record is deleted already, so a listener that runs the sweep's passes and holds the session
// consumers' grant observed that delete and deletes the consumer by name at its next interval
// (keepObserved, retryFailedDeletes), and the server's inactive threshold removes it where no such
// listener runs.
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
		m.deleteConsumer(ctx, d, sessionID, nil)
	}()
}

// deleteConsumer removes sessionID's consumer once the session's registration is gone, so the
// consumer holds a slot of the stream's consumer cap no longer rather than waiting out the
// server's inactivity threshold (inactiveThresholdFor, main.go). listed is the consumer's info
// when the caller holds it already and nil where reading it is the bus call's to do
// (bus.SessionConsumers.Delete); which caller holds one is this file's header. It reports whether
// the consumer is gone (tryDelete answers what else became of it); a failure is logged, not
// returned, since the deregistration that asked for it answers the same either way. A delete
// whose read of the session's record did not answer, or whose delete call failed, keeps the
// consumer's name, and the next interval deletes it by that name with no list
// (failedDeletes, retryFailedDeletes), on every listener.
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
// not the direct get every other read of that bucket makes, because on a replicated bucket a
// direct get is answered by whichever copy is near enough to current, and a copy that has not
// applied the registration's own write answers not found for a session that is live. Without
// both halves a clean stop answered session.EntryDeleted on the entry a relaunch replaced
// would take the live relaunch's consumer, and its relay would pause on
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
// creating anything.
//
// The floor the repair uses is the floor the delete recorded, and it is one value because one
// call records it and answers it (bus.SessionConsumers.Delete): the consumer it was read from
// is gone, so nothing moves that floor again, and the consumer that comes back comes back where
// the session's own resume record says it stopped. A delete that recorded nothing - a session
// id that names no consumer, a consumer the stream no longer held with no pending start behind
// it - answers 0, and the repair then starts at the start the session's record names alone,
// which is that session's own answer and never above its floor (registeredTarget).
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
// A listener whose NATS user may not manage session consumers deletes nothing while its refusal
// episode stands (grantRefused): the delete would be refused, and the episode's one warning has
// been logged already. Such a delete, and one the server refuses, keeps no name (failedDeletes).
func (m *sessionDelivery) deleteConsumer(ctx context.Context, d *listenerDeps, sessionID string, listed *jetstream.ConsumerInfo) bool {
	return m.tryDelete(ctx, d, sessionID, listed) == consumerDeleted
}

// tryDelete is deleteConsumer answering what the delete came to (consumerDelete), for the sweep's
// pass, which arms its next list on a consumer it left standing, and for the retry by name, which
// keeps the names it could not try. It keeps the name of a consumer whose delete failed and drops
// the name of one it deleted, of one whose session's record stands, and of one the server refused
// to delete for want of a grant. Whichever caller's delete it is, on whichever listener, one the
// server accepted writes the session's end line, how lapsed, where its read of the session's key
// found no message at all (endedByLapse).
func (m *sessionDelivery) tryDelete(ctx context.Context, d *listenerDeps, sessionID string, listed *jetstream.ConsumerInfo) consumerDelete {
	if m == nil || m.consumers == nil || m.grantRefused() {
		return consumerNotTried
	}
	// The wait for the session's lock has no bound of its own - a registration's write of its
	// entry or a relay restart holds it - so the budget for this delete's own calls starts once
	// the lock is held, as a relay restart times its calls from its turn and its lock
	// (sessionRelays.restart). A budget taken before the wait could be spent in it, and the
	// read below would then fail for a delay that cost the server nothing, leaving the consumer
	// to the retry. The budget runs on the session delivery's clock (sessionDelivery.clk), the
	// real clock in production.
	unlock := m.locks.lock(sessionID)
	defer func() { unlock() }()
	ctx, cancel := clock.WithShownTimeout(m.clk(), ctx, sessionConsumerCallTimeout)
	defer cancel()
	// Every call made under the lock is made under a context marked so (bus.WithLockHeld): a read
	// made while the main connection is down answers the loss at once, unsent, rather than waiting
	// for the connection with the lock held, and the wait for it is made with the lock released
	// (relockAfterReconnect), under the unmarked ctx.
	locked := bus.WithLockHeld(ctx)
	// A create of the session's consumer in flight (consumerCreate) is waited for, within its own
	// bound, before the bucket is read: a delete that read the bucket first could find the record
	// gone, delete nothing, and leave the consumer the create then lands behind it. The create
	// signals its end before its landing needs the session's lock (awaitCreate), and that landing,
	// which takes the lock after this delete, finds the session gone and does nothing (land).
	m.awaitCreate(ctx, sessionID)
	for {
		_, absent, err := d.sessions.RefreshNewestFromLeader(locked, sessionID)
		switch {
		case errors.Is(err, nats.ErrKeyNotFound):
			// The session is gone, so no registration of it is left to make the create a start
			// is kept for (keptCreate).
			m.forgetKept(sessionID)
		case m.relockAfterReconnect(ctx, sessionID, &unlock, err):
			continue
		case err != nil:
			m.logger.Warn("session consumer kept: the session's record could not be read",
				slog.String("session_id", sessionID), slog.String("error", err.Error()))
			m.failed.keep(sessionID)
			return consumerUnread
		default:
			m.logger.LogEvent(slog.LevelDebug, "session consumer kept: the session bucket holds a registration for it",
				slog.String("session_id", sessionID))
			m.failed.forget(sessionID)
			return consumerHeld
		}
		if m.beforeConsumerDelete != nil {
			m.beforeConsumerDelete(sessionID)
		}
		deleted, answered, err := m.consumers.DeleteAnswered(locked, sessionID, listed)
		// The messages the consumer still owed are expired, session_gone, counted here where the
		// delete took them: the clean stop's, the reaper's, the sweep's and the retry's deletes all
		// come through here, even when the selection record's later clear fails. A delete that found
		// no consumer, or whose own answer was lost, proves no expiry. A session that registers again
		// within the stream's age receives the messages again from the recorded floor, after a
		// hand-over.
		if deleted.Deleted {
			m.outcomes.expired(sessionID, expirySessionGone, deleted.Owed)
			endedByLapse(sessionID, absent)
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
		// The repair. A record the bucket holds now that this session's consumer is gone was
		// written by a registration that landed between the read above and this delete, and that
		// registration was answered 200 with consumer delivery, so the consumer comes back on the
		// filter and the start the record and the bucket's newest row ask for (registeredTarget),
		// at the floor the delete recorded. A repair whose connection was lost is made again on
		// the new connection, and the delete is not: the consumer is gone already. A repair that
		// created the consumer on any of its tries leaves the rewrite of the entry to this delete.
		if m.beforeDeleteRepair != nil {
			m.beforeDeleteRepair(sessionID)
		}
		created := false
		for {
			repair := m.repairRegistered(locked, d, sessionID, deleted.Floor, repairAfterDelete)
			created = created || repair.created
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

// endedByLapse is the one decision of a session's end line, how lapsed, for a delete of its
// current consumer the server accepted: absent says a leader read of the session's key found no
// message at all (session.SessionRegistry.RefreshNewestFromLeader). The bucket's maximum age leaves
// a lapsed record's key so, where a stop's or the reaper's delete leaves a marker until that age
// and wrote the session's end line itself (internal/session). The server accepts one delete of a
// consumer, so the line is written once, wherever that delete was sent from or finished.
func endedByLapse(sessionID string, absent bool) {
	if absent {
		eventline.NewSessionEnd(sessionID, eventline.SessionEndLapsed).Write()
	}
}

// finishedDeletes decides the end line of each session whose current consumer a consumer call of
// this listener deleted by finishing a delete an earlier call left open, one whose own server
// delete failed (bus.SessionConsumers.SetDeleteFinished): a registration's, a repair's, a relay's,
// a filter write's, an info read's or the sweep's cleanup of retired names. Such a call reads no
// session key, and its caller can hold the session's lock or a relay's turn around it, so each
// such delete is decided on a goroutine of its own: one leader read of the session's key, as
// tryDelete makes it, taken once the call's selection step has returned and under no lock, so no
// registration, delivery or stop waits for it or is ordered behind it (endedByLapse). A record, a
// stop's or the reaper's marker, or a read that does not answer writes no line. The last loses a
// lapse's line, as an accepted delete whose answer was lost does, and every read made once ctx,
// the listener's loops' context, has ended at the stop is one.
type finishedDeletes struct {
	ctx      context.Context
	delivery *sessionDelivery
	deps     *listenerDeps
	// running counts the decisions under way. The stop waits for none of them; a test waits for
	// them before it counts a session's lines.
	running sync.WaitGroup
	// beforeRead runs on a decision's goroutine before its read of the session's key; nil unless a
	// test sets it, to hold that read past the return of the call that finished the delete.
	beforeRead func(sessionID string)
}

// watchFinishedDeletes has m's session consumers hand each delete another consumer call finished
// to a finishedDeletes whose reads go through d's session registry and end with ctx. Every listener
// calls it as it starts its sweep's loop (startSessionConsumerSweep), the edge included; a delete a
// call finished earlier, while /v1 already served, is handed over then.
func watchFinishedDeletes(ctx context.Context, m *sessionDelivery, d *listenerDeps) *finishedDeletes {
	f := &finishedDeletes{ctx: ctx, delivery: m, deps: d}
	if m != nil && m.consumers != nil {
		m.consumers.SetDeleteFinished(f.finished)
	}
	return f
}

// finished starts the decision of sessionID's end line and returns at once, since it runs on the
// goroutine of the call that finished the delete.
func (f *finishedDeletes) finished(sessionID string) {
	f.running.Add(1)
	go func() {
		defer f.running.Done()
		if f.beforeRead != nil {
			f.beforeRead(sessionID)
		}
		ctx, cancel := clock.WithShownTimeout(f.delivery.clk(), f.ctx, sessionConsumerCallTimeout)
		defer cancel()
		_, absent, err := f.deps.sessions.RefreshNewestFromLeader(ctx, sessionID)
		endedByLapse(sessionID, absent && errors.Is(err, nats.ErrKeyNotFound))
	}()
}

// rewriteAfterDelete writes sessionID's entry back unchanged once this listener's repair after a
// delete created its consumer again, so the listener that answers the session, whose
// compare-and-swap at the revision it keeps is then lost, registers it in full and names the
// consumer's new start (session.SessionRegistry.RewriteUnchanged, each compare-and-swap counted
// on envoy_session_consumer_repair_rewrites_total as it is sent). It runs after the repair's
// fence has ended, so a fence that ended settled has read the row again before the first attempt.
//
// A refusal means another write of the entry landed between the attempt's read and its write,
// which may be that listener's own write at the revision it kept, and a lost answer cannot show
// whether the unchanged bytes landed, so each is read and written again at once; an attempt
// whose read failed is made again too. It ends when a write lands with its answer, when the entry
// is gone, since nothing then keeps the session, or when ctx, the delete's own budget, ends, each
// failed attempt writing its line. A rewrite that has not landed when ctx ends, at its deadline
// or at the stop's cancel of the key-value loops' context, goes to the listener's pending
// rewrites (sessionRewrites), which go on trying it on a context of their own, and which the
// ordered stop waits for before the main client's drain. So does one whose attempt failed
// because the connection is closed (nats.ErrConnectionClosed): no attempt on it can land, and
// trying again at once would spin until ctx ends, a line for each attempt, where the pending
// rewrites try again on their backoff.
func (m *sessionDelivery) rewriteAfterDelete(ctx context.Context, d *listenerDeps, sessionID string) {
	for ctx.Err() == nil {
		_, outcome, err := d.sessions.RewriteUnchanged(ctx, sessionID, m.checkCounters.SessionConsumerRepairRewrites)
		if outcome == session.RewriteLanded || outcome == session.RewriteEntryGone {
			return
		}
		logRewriteFailed(m.logger, sessionID, outcome, err)
		if errors.Is(err, nats.ErrConnectionClosed) {
			break
		}
	}
	m.rewrites.ask(sessionID)
}
