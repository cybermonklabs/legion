// The sweep of the stream's session consumers: the loop that runs every interval, and once as
// the receive term that holds it starts, and the pass it makes, which deletes the consumer of
// every session the session registry judges gone. It is the bound behind the deregistration's
// own delete (sessionDelivery.deleteAfterAnswer, session_consumer_delete.go), which reaches only
// a registration this listener removed.

package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
)

// defaultSessionConsumerSweepInterval is how often the sweep runs when
// ENVOY_SESSION_CONSUMER_SWEEP_INTERVAL names no other period. It is the bound this sweep
// promises: a session that ended without deregistering holds its slot of the stream's consumer
// cap until one pass after its record leaves the envoy_sessions bucket - the session reaper's
// first pass past the gone horizon, or the bucket's own maximum age, whichever comes first -
// since a pass deletes only where the bucket answers nats.ErrKeyNotFound. The server's own
// inactive threshold is derived to stand above that bound and backs it up
// (inactiveThresholdFor, main.go). Five minutes is the cadence the listener's other
// backstop loops run at, and a pass costs one consumer list on a fleet whose sessions are all
// live.
const defaultSessionConsumerSweepInterval = 5 * time.Minute

// sessionConsumerSweepCap is how many consumers one pass deletes. A hub that has been running
// since before this sweep existed holds a consumer for every session that ever ended without
// deregistering, and deleting thousands of them at once would send the server thousands of
// deletes - each a resume record, an info read and a delete - beside the consumer calls the live
// registrations are making. The pass takes the first 256 it confirms, in whatever order the list
// answered, and leaves the rest standing: the next pass finds them gone still and takes 256
// more, so the backlog drains over as many passes as it takes while every pass stays this small.
// 256 is the page the consumer list itself reads (bus.SessionConsumers.ListSessionConsumers).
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

// sessionConsumerSweep deletes the consumers of sessions that have ended. A session that
// deregisters has its consumer deleted with its registration (deleteSessionHandler), and a
// session that simply ended - its pane closed, its box rebooted, its listener killed - never
// deregisters anything: without this sweep its consumer holds a slot of the stream's consumer cap
// until the server's inactivity threshold reaches it. This is also what retires the consumers
// already on a hub, left there by every session that ended before this sweep existed.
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
	// relays holds this pod's receive term (sessionRelays.owned), which the pass requires: a pod
	// that relays nothing sweeps nothing either. Inside holderLoops the term's own context
	// already stops a pass, so that check is for a caller that starts the sweep elsewhere.
	relays *sessionRelays
	// edge is set for an edge listener, whose grant writes no sentinel of the selection bucket
	// (natsgrant.Edge): its pass leaves ending replay mode (endReplay), a rewrite of the sentinel,
	// to the shared listeners' sweeps.
	edge   bool
	logger *logging.Logger
}

// startSessionConsumerSweep runs a pass every interval, at the phase phase in it (startSweep,
// sweepPhase), under the context that receive term's holder-only loops run under (holderLoops,
// main.go), on the real clock.
func startSessionConsumerSweep(ctx context.Context, sweep *sessionConsumerSweep, interval, phase time.Duration) <-chan struct{} {
	return startSweep(ctx, clock.Real(), interval, phase, sweep.pass)
}

// pass deletes the consumer of every session the registry judges gone, trying at most
// sessionConsumerSweepCap of them. It reads every session consumer the stream holds in one call
// (bus.SessionConsumers.ListSessionConsumers), so a fleet whose sessions are all live costs one
// list and a cache read per consumer, with no round trip of its own for any of them.
//
// A session the registry answers live or unresponsive is left alone: an unresponsive session is
// not a dead one, its messages are stored for it, and its consumer is what delivers them when it
// answers again. A session the registry answers gone is handed to the delete, which confirms
// that judgement against the bucket itself under the session's lock and deletes only where the
// bucket answers nats.ErrKeyNotFound (sessionDelivery.deleteConsumer): a read that did not
// answer, and a record the bucket does hold, each leave that consumer standing for the next
// pass. A session another listener registered between that read and the delete is given its
// consumer back by the delete itself, from the record and the row the bucket then holds and at
// the floor it recorded (repairRegistered), so no pass of this sweep leaves a live session
// without one. The pass makes no read of the bucket of its own - it did, before this delete took
// the lock, and the two asked the bucket the same question - so a swept consumer costs one
// bucket read rather than two, and only the read under the lock, which no registration of this
// listener's can land behind, decides anything.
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
// user they would be refused every pass forever.
//
// One line a pass names what it found, and a pass that lists no consumer at all writes none: a
// box whose listener holds no session costs no log line every interval.
func (s *sessionConsumerSweep) pass(ctx context.Context) {
	if !s.trusted() || s.delivery.grantRefused() {
		return
	}
	started := time.Now()
	listCtx, cancel := context.WithTimeout(ctx, sessionConsumerCallTimeout)
	sets, err := s.delivery.consumers.SessionConsumerSets(listCtx)
	cancel()
	if err != nil {
		if ctx.Err() == nil && !s.delivery.grantRefusal("list the session consumers", "", err) {
			s.logger.LogEvent(slog.LevelWarn, "session consumer sweep could not list the session consumers",
				slog.String("error", err.Error()))
		}
		return
	}
	// For each session the consumer the server created last: in the fixed mode its one consumer,
	// and in the fresh mode the delete takes it as its listed info only when it is the current.
	listed := bus.NewestOfEach(sets)
	if !s.edge {
		s.endReplay(ctx, sets)
	}
	if len(listed) == 0 {
		return
	}
	gone, tried, deleted := 0, 0, 0
	for sessionID, info := range listed {
		if ctx.Err() != nil {
			return
		}
		if _, state := s.sessions.Lookup(sessionID); state != session.Gone {
			continue
		}
		gone++
		if tried >= sessionConsumerSweepCap {
			continue
		}
		tried++
		// The info the list already answered is handed to the delete, which records the
		// consumer's floor from it rather than reading the consumer again: a session the
		// delete confirms gone has nobody left to move that floor.
		if s.delivery.deleteConsumer(ctx, s.deps, sessionID, info) {
			deleted++
		}
	}
	// gone counts the consumers whose session this listener's copy of the bucket reads gone, and
	// deleted those the delete then removed. gone above deleted is the backlog this pass left:
	// the sessions its cap held back, those whose record the bucket still holds or would not
	// answer for, and those whose delete failed, which writes a line of its own
	// (sessionDelivery.deleteConsumer). Each is reached again next pass. In the fresh mode the
	// line also counts the retired names the pass deleted (cleanRetired).
	attrs := []slog.Attr{
		slog.Int("listed", len(listed)),
		slog.Int("gone", gone),
		slog.Int("deleted", deleted),
		slog.Int("left", len(listed)-deleted),
		slog.Int64("took_ms", time.Since(started).Milliseconds()),
	}
	if s.delivery.consumers.Fresh() {
		attrs = append(attrs, slog.Int("retired_deleted", s.cleanRetired(ctx, sets, sessionConsumerSweepCap-tried)))
	}
	s.logger.Info("session consumer sweep pass", attrs...)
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
// and the server removes it at its inactive threshold; replay mode lasts until then. An edge
// listener's pass does not call it: its grant writes no sentinel.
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
// on the stream, so it runs only where all three hold: this pod serves its machine's receive
// term, so it is the pod of its machine that serves the session consumers at all; the copy's
// first read of the bucket has completed (CacheReady); and the copy may be served and needs no
// read of its own (Servable, NeedsRead), which a listener whose watcher lost its connection fails
// until the read that restores it. A pass that is not trusted does nothing and says nothing: the
// states it waits on are each reported elsewhere, by /healthz and by the watcher's own lines.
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
