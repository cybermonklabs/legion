// The sweep of the stream's session consumers: the loop that runs every interval, at the
// listener's phase in it, and the pass it makes, which deletes the consumer of every session the
// session registry judges gone. In the fixed naming mode (ENVOY_CONSUMER_NAMES unset or fixed) a
// pass lists the stream's consumers only for a cause: the first pass after this task gains its
// machine's durable binding reads the list the relays made then, and every other list is armed by
// a session record that lapsed with no delete, or by a pass that could not finish. In the fresh
// naming mode every trusted pass makes a list of its own, with a cause or none, once the list of
// the binding's gain has come, because that list is also what ends the selection bucket's replay
// mode (endReplay) and deletes each session's retired consumer names (cleanRetired). The same
// loop deletes by name, with no list, the consumer of each session whose delete failed
// (sessionDelivery.retryFailedDeletes), on every listener, and, on a listener that runs the passes
// and has held the session consumers' grant, of each session whose record's delete its session
// copy observed and it did not make (sessionDelivery.keepObserved); an edge listener runs that
// retry and no pass. The sweep is the bound behind the deregistration's and the reaper's own
// deletes (session_consumer_delete.go), which reach only a record that a delete took.

package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
)

// defaultSessionConsumerSweepInterval is the sweep's interval when
// ENVOY_SESSION_CONSUMER_SWEEP_INTERVAL names no other period. A record the session reaper deletes
// takes a consumer-delete attempt with it, or leaves its name for the next interval's retry when
// that delete failed. A delete of a record that another listener made leaves the session's name,
// on every listener that runs the passes and has held the session consumers' grant, for one try
// by name at the next interval (session.SessionRegistry.OnDelete): the listener that made it may
// have deleted no consumer, as one whose user may not manage session consumers does not. A record
// the bucket's own maximum age drops lapses in the session cache with no delete, found at its
// deadline or absent from a completed read after recovery; either arms the next pass's list
// (session.SessionRegistry.OnLapse). The pass deletes only where the bucket answers
// nats.ErrKeyNotFound; its cap and any failed prerequisite leave work for later intervals. The
// server's inactive threshold includes one sweep interval and a margin for those later attempts
// (inactiveThresholdFor, main.go), and removes consumers no listener delete reaches without
// recording a resume floor. Five minutes is the cadence the listener's other backstop loops run
// at; in the fixed naming mode a pass with no cause costs no list.
const defaultSessionConsumerSweepInterval = 5 * time.Minute

// sessionConsumerSweepCap is how many consumers one pass deletes, and how many names one retry
// by name tries (retryFailedDeletes). A hub that has been running since before this sweep existed
// holds a consumer for every session that ever ended without deregistering, and deleting
// thousands of them at once would send the server thousands of deletes - each a resume record,
// an info read and a delete - beside the consumer calls the live registrations are making. The
// pass takes the first 256 it confirms, in whatever order the list answered, leaves the rest
// standing and arms the next pass, which finds them gone still and takes 256 more, so the backlog
// drains over as many passes as it takes while every pass stays this small. 256 is the page the
// consumer list itself reads (bus.SessionConsumers.ListSessionConsumers).
const sessionConsumerSweepCap = 256

// sweptSessions is what the sweep asks of the session registry (session.SessionRegistry): the
// state the fleet's record puts a session in and whether this listener's copy of that record
// may be read at all. The read of the bucket itself is the delete's own, made under the
// session's lock through the listener's stores (deps, sessionDelivery.deleteConsumer). It is an
// interface because a copy whose cache is not ready is the one state
// a test cannot put a real registry into: a registry's readiness is released once and never
// taken back (kvwatch.Watcher.Ready), and that state is where the pass must delete nothing.
type sweptSessions interface {
	// CacheReady reports whether the copy's first read of the session bucket has completed.
	CacheReady() bool
	// Servable reports whether the copy may be served at all, nil when it may.
	Servable() error
	// NeedsRead reports whether the copy does not follow its bucket with no read under way.
	NeedsRead() bool
	// Lookup is the session's record and the state that record puts it in.
	Lookup(sessionID string) (session.SessionEntry, session.State)
}

// sessionRecordEnds is the session cache's report of the records that left it with no delete this
// listener made (session.SessionRegistry): each that lapsed with no delete at all (OnLapse), which
// arms the sweep's next list, and each another listener deleted (OnDelete), whose consumer name a
// listener that has held the session consumers' grant keeps for the next interval's retry by name
// (sessionDelivery.keepObserved).
type sessionRecordEnds interface {
	OnLapse(lapsed func(sessionID string)) (stop func())
	OnDelete(deleted func(sessionID string)) (stop func())
}

// sessionConsumerSweep deletes the consumers of sessions that have ended. A session that
// deregisters has its consumer deleted with its registration (deleteSessionHandler), and a
// session the reaper takes has it deleted with its record (session.SessionReaper.DeleteConsumer);
// a session that simply ended - its pane closed, its box rebooted, its listener killed - and
// whose record the bucket's maximum age dropped before any reaper reached it has nothing
// deleted: without this sweep its consumer holds a slot of the stream's consumer cap until the
// server's inactivity threshold reaches it. This is also what retires the consumers already on a
// hub, left there by every session that ended before this sweep existed: the first pass after
// the gain of the binding judges every consumer the stream holds.
//
// The sweep holds its causes, and in the fixed naming mode a pass lists the stream's consumers
// only while one stands (pendingLocked): the sweep has not settled since it was made, a record
// lapsed with no delete (lapsed), or a pass could not finish, including one skipped over an
// untrusted session copy. So a fleet whose sessions all live, whose copies stay trusted and whose
// ends all go through a delete costs no list at all after the start's. In the fresh naming mode
// every trusted pass lists, with a cause or none (pass).
type sessionConsumerSweep struct {
	// delivery owns the session-consumer connection the pass lists and deletes through, and the
	// per-session lock its delete takes (sessionDelivery.deleteConsumer).
	delivery *sessionDelivery
	// sessions is the fleet's record of which sessions have ended.
	sessions sweptSessions
	// deps is the listener's stores the delete reads the session's record from the bucket's
	// leader through, and gives the consumer back to a session whose record is there from
	// (sessionDelivery.deleteConsumer, repairRegistered).
	deps *listenerDeps
	// relays holds this task's machine durable binding (sessionRelays.owned), which the pass
	// requires: the task of a rolling deploy that relays nothing sweeps nothing either. Each
	// gain of that binding hands the sweep the list the relays made then (bindingListed).
	relays *sessionRelays
	logger *logging.Logger

	// mu guards the causes below, which the session cache's lapse hook (lapsed), the relays'
	// gain and loss of the binding (bindingGained, bindingListed, bindingLost) and the passes
	// write.
	mu sync.Mutex
	// arms counts the causes armed (armLocked). settled is set, and settledAt holds arms, once a
	// pass listed the consumers and deleted the consumer of every gone session it found, or once
	// the relays handed the list of a gain of the binding, which covers every cause armed before
	// it; a cause stands while settled is unset, as in a sweep just made, or while arms has moved
	// past settledAt (pendingLocked).
	arms      uint64
	settled   bool
	settledAt uint64
	// owed is set from a gain of the binding until the relays hand the list they make for it, so
	// no pass lists while that list is on its way.
	owed bool
	// bound is the list of the last gain of the binding (sessionRelays.listConsumers), until a
	// pass reads it; nil otherwise. Nothing writes the map once the relays made it.
	bound map[string]*jetstream.ConsumerInfo
}

// newSessionConsumerSweep is the sweep of a listener that runs its passes, every listener but an
// edge one (edge nil), handed to relays so that its first pass after each gain of the durable
// binding reads the list the relays made then (sessionRelays.sweep). It is made before the
// binding is first gained. An edge listener runs no pass and gets nil: the shared listeners'
// passes judge the sessions of every machine, an edge's among them, and the edge's own failed
// deletes are tried again by name (retryFailedDeletes).
func newSessionConsumerSweep(edge *edgeGrant, delivery *sessionDelivery, sessions sweptSessions, deps *listenerDeps, relays *sessionRelays, logger *logging.Logger) *sessionConsumerSweep {
	if edge != nil {
		return nil
	}
	sweep := &sessionConsumerSweep{delivery: delivery, sessions: sessions, deps: deps, relays: relays, logger: logger}
	relays.sweep = sweep
	return sweep
}

// startSessionConsumerSweep runs, every interval at the phase phase in it (startSweep,
// sweepPhase) on clk, under the context the listener's other KV loops run under, the retry by
// name of every consumer name kept for it (sessionDelivery.retryFailedDeletes), and then a pass of
// sweep where the listener runs one (newSessionConsumerSweep). Such a listener hooks on ends, until
// ctx ends, the sweep's lapse cause (lapsed) and the keep of the consumer name of each record
// delete its session copy observed and it did not make (sessionDelivery.keepObserved), which the
// next interval's retry tries once; an edge listener hooks neither. The retry runs first, so a
// consumer it deletes is one the pass's list no longer holds. Main runs it on the real clock.
func startSessionConsumerSweep(ctx context.Context, clk clock.Clock, delivery *sessionDelivery, deps *listenerDeps, sweep *sessionConsumerSweep, ends sessionRecordEnds, interval, phase time.Duration) <-chan struct{} {
	if sweep == nil {
		return startSweep(ctx, clk, interval, phase, func(ctx context.Context) { delivery.retryFailedDeletes(ctx, deps) })
	}
	context.AfterFunc(ctx, ends.OnLapse(sweep.lapsed))
	context.AfterFunc(ctx, ends.OnDelete(delivery.keepObserved))
	return startSweep(ctx, clk, interval, phase, func(ctx context.Context) {
		delivery.retryFailedDeletes(ctx, deps)
		sweep.pass(ctx)
	})
}

// lapsed is the session cache's lapse hook (session.SessionRegistry.OnLapse): a record that
// lapsed with no delete took no consumer with it, so the next pass lists.
func (s *sessionConsumerSweep) lapsed(string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.armLocked()
}

// armLocked arms the next pass's list. Callers hold s.mu.
func (s *sessionConsumerSweep) armLocked() { s.arms++ }

// pendingLocked reports whether a cause stands for the next pass's list. Callers hold s.mu.
func (s *sessionConsumerSweep) pendingLocked() bool { return !s.settled || s.arms != s.settledAt }

// settleLocked records that no cause armed up to at stands. Callers hold s.mu.
func (s *sessionConsumerSweep) settleLocked(at uint64) {
	s.settled = true
	s.settledAt = max(s.settledAt, at)
}

// bindingGained is the relays' word that this task gained its machine's durable binding
// (sessionRelays.setOwned): the list they make for it is on its way, and no pass lists until it
// comes. It does nothing on a listener with no sweep.
func (s *sessionConsumerSweep) bindingGained() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.owed, s.bound = true, nil
}

// bindingLost is the relays' word that this task lost the binding: no list is owed, and one held
// is of a binding gone. It does nothing on a listener with no sweep.
func (s *sessionConsumerSweep) bindingLost() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.owed, s.bound = false, nil
}

// bindingListed hands the sweep the list the relays made when this task gained the binding
// (sessionRelays.listConsumers), nil where that list failed. A list covers every cause armed
// before it, since it holds every consumer the stream held then, and the next pass reads it in
// place of a list of its own; a list that failed arms the next pass's own. It does nothing on a
// listener with no sweep.
func (s *sessionConsumerSweep) bindingListed(listed map[string]*jetstream.ConsumerInfo) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.owed = false
	if listed == nil {
		s.armLocked()
		return
	}
	s.bound = listed
	s.settleLocked(s.arms)
}

// pass deletes the consumer of every session the registry judges gone, trying at most
// sessionConsumerSweepCap of them, over the stream's session consumers: the list the relays made
// when this task gained the binding, where no cause armed since then stands, or else, while a
// cause stands, one list of its own (bus.SessionConsumers.SessionConsumerSets, with each
// session's newest consumer taken from it, bus.NewestOfEach), which reads them all in a few calls
// and costs a cache read per consumer, with no round trip of its own for any of them. A trusted
// pass with no cause and no list of the binding lists nothing and does nothing, and so does one
// while the binding's list is still on its way.
//
// That holds in the fixed naming mode, the mode a listener runs with ENVOY_CONSUMER_NAMES unset or
// fixed. In the fresh mode every trusted pass makes a list of its own, with a cause or none, and
// never reads the binding's list, whose sets of consumers no relay keeps; only a pass while the
// binding's list is on its way does nothing, as in the fixed mode. Its list is also what ends the
// selection bucket's replay mode once no orphan its sentinel names is listed (endReplay), and what
// each session's retired consumer names are deleted from (cleanRetired), and listing for those
// only on a cause would need causes of their own (a standing replay mode, a retirement) that the
// fresh mode's record does not report. Its causes, kept as in the fixed mode, decide nothing of
// its list. Every list a pass makes runs endReplay, which does nothing in the fixed mode.
//
// The pass settles its causes only when it listed and deleted the consumer of every gone session
// it found, or handed it to the retry by name: a delete whose call failed keeps the consumer's
// name, and the next interval deletes it by that name with no list (retryFailedDeletes). It arms
// the next pass when it left the consumer of a gone session standing: past its cap, on a read of
// the bucket's leader that did not answer, on a record the bucket still holds, or on a delete the
// server refused for want of a grant. A pass whose copy of the sessions is not to be trusted
// arms the next pass even when no cause or binding list stood. It drops any binding list it
// held, which only grows older, so the next trusted pass lists afresh. A failed list keeps its
// cause. A refusal episode alone keeps causes as they stood and arms one only when it drops a
// binding list, so a still-refused grant does not make a settled sweep list again.
//
// A session the registry answers live or unresponsive is left alone: an unresponsive session is
// not a dead one, its messages are stored for it, and its consumer is what delivers them when it
// answers again. A session the registry answers gone is handed to the delete, which confirms
// that judgement against the bucket itself under the session's lock and deletes only where the
// bucket answers nats.ErrKeyNotFound (sessionDelivery.deleteConsumer). A session another
// listener registered between that read and the delete is given its consumer back by the delete
// itself, from the record and the row the bucket then holds and at the floor it recorded
// (repairRegistered), so no pass of this sweep leaves a live session without one. The pass makes
// no read of the bucket of its own - it did, before this delete took the lock, and the two asked
// the bucket the same question - so a swept consumer costs one bucket read rather than two, and
// only the read under the lock, which no registration of this listener's can land behind,
// decides anything.
//
// The pass deletes the consumer of a session this listener never owned, and that is the normal
// case: a session's consumer outlives the listener that created it, so the consumers of a box
// whose listener died with its sessions are deleted by whichever listener sweeps next. Nothing is
// taken from a session that way, because the pass deletes only where the shared session bucket
// holds no registration at all: no listener owns such a session, no relay restarts its consumer,
// and the one call that creates it again is a fresh registration's (bus.SessionConsumers.Ensure),
// which creates it at the session's resume point - the floor the delete records before it removes
// the consumer (bus.SessionConsumers.Delete) - and so loses the session none of its stored
// messages. The session registry is the fleet's record rather than one listener's view, which is
// how the session reaper already treats it (internal/session/reaper.go).
//
// A listener whose NATS user may not manage session consumers passes over the whole sweep while
// its refusal episode stands (sessionDelivery.grantRefused), its one warning having been logged
// already: the list and every delete would be refused, and on Dispatch's user and every host
// user they would be refused at every episode's end forever.
//
// One line a pass names what it found, and a pass that judges no consumer at all writes none: a
// box whose listener holds no session costs no log line.
//
// A list whose connection was lost (bus.ErrRequestLostWithConnection) is made again once the
// connection is back, inside the list's budget (bus.Reconnected); the pass holds nothing while it
// waits. The session consumers' client answers a request made while its connection is down,
// reconnecting or closed, with that error at once, so without this a pass made during a reconnect,
// or before a closed connection's replacement, would be skipped.
func (s *sessionConsumerSweep) pass(ctx context.Context) {
	trusted := s.trusted()
	if !trusted || s.delivery.grantRefused() {
		s.mu.Lock()
		if !trusted || s.bound != nil {
			s.armLocked()
		}
		s.bound = nil
		s.mu.Unlock()
		return
	}
	s.mu.Lock()
	if s.owed {
		s.mu.Unlock()
		return
	}
	// In the fresh naming mode every trusted pass lists (the doc above), so it never reads the
	// binding's list, whose sets of consumers no relay keeps.
	list, armedAt, listed := s.pendingLocked() || s.delivery.consumers.Fresh() || s.deps.registeredDelivery != nil, s.arms, s.bound
	s.bound = nil
	s.mu.Unlock()
	if !list && listed == nil {
		return
	}
	started := time.Now()
	// The list of the binding is as old as the gain, up to an interval or more, so the delete reads
	// each consumer it takes from that list itself (bus.SessionConsumers.Delete with no info):
	// the consumer's floor may have moved since, and the floor the delete records is the one a
	// session that comes back starts from. A list this pass made hands the delete the info it
	// answered: a session the delete confirms gone has nobody left to move that floor.
	fromBinding := !list
	var sets map[string][]*jetstream.ConsumerInfo
	if list {
		listCtx, cancel := clock.WithShownTimeout(s.delivery.clk(), ctx, sessionConsumerCallTimeout)
		var err error
		sets, err = s.delivery.consumers.SessionConsumerSets(listCtx)
		for bus.Reconnected(listCtx, err) {
			sets, err = s.delivery.consumers.SessionConsumerSets(listCtx)
		}
		cancel()
		if err != nil {
			if ctx.Err() == nil && !s.delivery.grantRefusal("list the session consumers", "", err) {
				s.logger.LogEvent(slog.LevelWarn, "session consumer sweep could not list the session consumers",
					slog.String("error", err.Error()))
			}
			return
		}
		// For each session the consumer the server created last: in the fixed mode its one
		// consumer, and in the fresh mode the delete takes it as its listed info only when it is the
		// current.
		listed = bus.NewestOfEach(sets)
		s.endReplay(ctx, sets)
	}
	gone, tried, deleted, retried, left := 0, 0, 0, 0, 0
	registrationChecks, registrationsDeleted := 0, 0
	for sessionID, info := range listed {
		if ctx.Err() != nil {
			return
		}
		// The suffix is an exact registration key, not a session name.
		// Keep it in the census but never interpret absence of that fake KV
		// session name as proof that this durable may be deleted.
		if id, ok := strings.CutPrefix(sessionID, bus.RegistrationConsumerKey("")); ok && deliveryUUID(id) {
			if s.deps.registeredDelivery != nil && registrationChecks < sessionConsumerSweepCap {
				registrationChecks++
				if s.retireRegistration(ctx, id, sessionID) {
					registrationsDeleted++
				}
			}
			continue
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
		if fromBinding {
			info = nil
		}
		switch s.delivery.tryDelete(ctx, s.deps, sessionID, info) {
		case consumerDeleted:
			deleted++
		case consumerFailed:
			retried++
		default:
			left++
		}
	}
	s.mu.Lock()
	if left > 0 {
		s.armLocked()
	} else {
		s.settleLocked(armedAt)
	}
	s.mu.Unlock()
	if len(listed) == 0 {
		return
	}
	// gone counts the consumers whose session this listener's copy of the bucket reads gone, and
	// deleted those the delete then removed. retried counts those whose delete failed, whose names
	// the next interval deletes by name (retryFailedDeletes), and each writes a line of its own
	// (sessionDelivery.deleteConsumer). left counts the rest, which arm the next pass: those its
	// cap held back, and those whose record the bucket still holds or would not answer for. In the
	// fresh mode the line also counts the retired names the pass deleted (cleanRetired).
	attrs := []slog.Attr{
		slog.Int("listed", len(listed)),
		slog.Bool("binding_list", fromBinding),
		slog.Int("gone", gone),
		slog.Int("deleted", deleted),
		slog.Int("registrations_deleted", registrationsDeleted),
		slog.Int("retried_by_name", retried),
		slog.Int("left_gone", left),
		slog.Int("left", len(listed)-deleted-registrationsDeleted),
		slog.Int64("took_ms", time.Since(started).Milliseconds()),
	}
	if s.delivery.consumers.Fresh() {
		attrs = append(attrs, slog.Int("retired_deleted", s.cleanRetired(ctx, sets, sessionConsumerSweepCap-tried)))
	}
	s.logger.Info("session consumer sweep pass", attrs...)
}

func (s *sessionConsumerSweep) retireRegistration(ctx context.Context, id, key string) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*oauthwire.DeliveryCurrentCallTimeout)
	defer cancel()
	retired, err := s.deps.deliveryBroker.request(ctx, oauthwire.DeliveryRegistrationRequest{Operation: "retired", ID: id})
	if err != nil {
		return false
	}
	// Use the real session's authoritative record. The registration is
	// already terminal, so a new registration of the session cannot own key.
	if _, err := s.deps.sessions.RefreshFromLeader(ctx, retired.Session); !errors.Is(err, nats.ErrKeyNotFound) {
		return false
	}
	unlock, err := s.delivery.locks.lockWithin(ctx, key)
	if err != nil {
		return false
	}
	defer unlock()
	_, deleted, err := s.delivery.consumers.DeleteAnswered(bus.WithLockHeld(ctx), key, nil)
	if err != nil {
		s.logger.Warn("listener kept a retired registration durable", slog.String("registration_id", id), slog.String("error", err.Error()))
	}
	return deleted && err == nil
}

// cleanRetired deletes, in the fresh mode, the retired names of each session the stream holds more
// than one consumer of (bus.SessionConsumers.CleanRetired, which deletes only the names the
// session's record retired, never its current and never by name), trying at most limit sessions,
// and answers how many names it deleted. A session whose record cannot be read keeps its
// consumers for the next pass.
func (s *sessionConsumerSweep) cleanRetired(ctx context.Context, sets map[string][]*jetstream.ConsumerInfo, limit int) int {
	deleted := 0
	for sessionID, set := range sets {
		if limit <= 0 || ctx.Err() != nil {
			break
		}
		if len(set) < 2 {
			continue
		}
		limit--
		callCtx, cancel := context.WithTimeout(ctx, sessionConsumerCallTimeout)
		n, err := s.delivery.consumers.CleanRetired(callCtx, sessionID)
		cancel()
		if err != nil {
			s.logger.Warn("session consumer sweep could not delete a session's retired consumers",
				slog.String("session_id", sessionID), slog.String("error", err.Error()))
		}
		deleted += n
	}
	return deleted
}

// endReplay ends the selection bucket's replay mode, in the fresh mode, once none of the orphans
// its sentinel lists is among the consumers this pass listed (bus.SessionConsumers.EndReplay, which
// does nothing in the fixed mode). A listed orphan is one no record selects, so no relay pulls it
// and the server removes it at its inactive threshold; replay mode lasts until then. Only the
// passes of shared listeners call it: an edge listener runs no pass (newSessionConsumerSweep), and
// its grant writes no sentinel.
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

// trusted reports whether this listener's copy of the session bucket may be swept on. A pass that
// read a cold or stale copy would find every session of the fleet gone and delete every consumer
// on the stream, so it runs only where all three hold: this task holds its machine's durable
// binding, so it is the task of its machine that serves the session consumers at all; the copy's
// first read of the bucket has completed (CacheReady); and the copy may be served and needs no
// read of its own (Servable, NeedsRead), which a listener whose watcher lost its connection fails
// until the read that restores it. A pass that is not trusted lists and deletes nothing, arms
// its next trusted pass and says nothing: /healthz and the watcher's own lines report those states.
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
