package main

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
)

const presenceInterval = 60 * time.Second

var presenceIntervalBuild string

var listenerPresenceInterval = listenerBuildDuration("presenceIntervalBuild", presenceIntervalBuild, presenceInterval)

const presenceReadLimit = 256

type presenceReads interface {
	StreamPresence(ctx context.Context) (bus.StreamPresence, error)
	ReadSequencePresence(ctx context.Context, stream string, binding bus.SequenceBinding, targets []bus.SequenceTarget) []bus.SequenceResult
}

type streamPresenceReads struct {
	consumers *bus.SessionConsumers
	client    *bus.Client
}

func (r streamPresenceReads) StreamPresence(ctx context.Context) (bus.StreamPresence, error) {
	return r.consumers.StreamPresence(ctx)
}

func (r streamPresenceReads) ReadSequencePresence(ctx context.Context, stream string, binding bus.SequenceBinding, targets []bus.SequenceTarget) []bus.SequenceResult {
	return r.client.ReadSequencePresence(ctx, stream, binding, targets)
}

type presenceObserver struct {
	relays   *sessionRelays
	reads    presenceReads
	logger   *logging.Logger
	state    bus.StreamPresence
	present  map[uint64]struct{}
	readTo   uint64
	sweepTo  uint64
	again    []uint64
	clock    clock.Clock
	walkHeld bool
}

func newPresenceObserver(relays *sessionRelays, reads presenceReads, logger *logging.Logger) *presenceObserver {
	return &presenceObserver{relays: relays, reads: reads, logger: logger, present: map[uint64]struct{}{}}
}

func startPresenceObserver(ctx context.Context, relays *sessionRelays, reads presenceReads, clk clock.Clock, interval time.Duration, logger *logging.Logger) (done <-chan struct{}) {
	o := newPresenceObserver(relays, reads, logger)
	o.clock = clk
	ended := make(chan struct{})
	ticks := clock.NewTicker(clk, interval, false)
	go func() {
		defer close(ended)
		defer observeBeforePresenceExit()
		defer ticks.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticks.C():
				ticks.Took()
				o.cycle(ctx)
				ticks.Next()
			}
		}
	}()
	return ended
}

func (o *presenceObserver) cycle(ctx context.Context) {
	if state, err := o.reads.StreamPresence(ctx); err == nil {
		o.relays.holdStreamFront(state.StreamID, state.FirstSeq)
	}
	o.walkExpiry(ctx)
	since := o.relays.presenceReadStarts()
	state, err := o.reads.StreamPresence(ctx)
	if err != nil {
		if ctx.Err() == nil {
			o.logger.Warn("presence observer could not read the stream's state; no owed message is judged this cycle",
				slog.String("error", err.Error()))
		}
		return
	}
	o.relays.holdStreamFront(state.StreamID, state.FirstSeq)
	if state != o.state {
		if state.StreamID != o.state.StreamID {
			o.readTo, o.sweepTo, o.again = 0, 0, nil
		}
		o.state = state
		clear(o.present)
	}
	owed := o.relays.presenceSweep(state.StreamID, state.FirstSeq, since)
	for seq := range o.present {
		if _, found := slices.BinarySearch(owed, seq); !found {
			delete(o.present, seq)
		}
	}
	queue := slices.DeleteFunc(owed, func(seq uint64) bool {
		_, present := o.present[seq]
		return present
	})
	if state.NumDeleted == 0 || len(queue) == 0 {
		o.again = nil
		o.relays.outcomes().presenceBacklog(0)
		return
	}
	results := o.reads.ReadSequencePresence(ctx, bus.Stream, bus.SequenceBinding{StreamID: state.StreamID}, o.nextReads(queue))
	o.readsEnded(results, queue[len(queue)-1])
	waiting := len(queue)
	var unresolved *bus.SequenceResult
	for i := range results {
		result := &results[i]
		switch result.Presence {
		case bus.SequencePresent:
			o.present[result.Sequence] = struct{}{}
			waiting--
		case bus.SequenceAbsent:
			o.relays.presenceRemoved(state.StreamID, result.Sequence)
			waiting--
		default:
			if unresolved == nil {
				unresolved = result
			}
		}
	}
	o.relays.outcomes().presenceBacklog(waiting)
	if unresolved != nil && ctx.Err() == nil {
		o.logger.Warn("presence observer could not resolve an owed message; unresolved messages wait for a later cycle",
			slog.Uint64("stream_seq", unresolved.Sequence), slog.Int("waiting", waiting), slog.String("error", unresolved.Err.Error()))
	}
}

func (o *presenceObserver) walkExpiry(ctx context.Context) {
	err := o.relays.walkExpiry(ctx, cmp.Or[clock.Clock](o.clock, clock.Real()).Now())
	if ctx.Err() != nil {
		return
	}
	if err != nil && !o.walkHeld {
		o.logger.Warn("expiry walk stopped early because a read or write it needs failed; each cycle goes on from the last message whose recipients are all recorded", slog.String("error", err.Error()))
	}
	o.walkHeld = err != nil
}

func (o *presenceObserver) nextReads(queue []uint64) []bus.SequenceTarget {
	o.again = slices.DeleteFunc(o.again, func(seq uint64) bool {
		_, waits := slices.BinarySearch(queue, seq)
		return !waits
	})
	from, _ := slices.BinarySearch(queue, o.readTo+1)
	to, _ := slices.BinarySearch(queue, o.sweepTo+1)
	to = max(from, to)
	order := [][]uint64{queue[from:to], queue[:from], queue[to:]}
	if len(o.again) > 0 {
		order = [][]uint64{o.again}
	}
	targets := make([]bus.SequenceTarget, 0, min(len(queue), presenceReadLimit))
	for _, seqs := range order {
		for _, seq := range seqs[:min(len(seqs), cap(targets)-len(targets))] {
			targets = append(targets, bus.SequenceTarget{Sequence: seq})
		}
	}
	return targets
}

func (o *presenceObserver) readsEnded(results []bus.SequenceResult, highest uint64) {
	again := len(o.again) > 0
	o.again = nil
	for i, result := range results {
		if !again {
			if result.Sequence <= o.readTo || result.Sequence > o.sweepTo {
				o.sweepTo = highest
			}
			o.readTo = result.Sequence
		}
		if !result.Answered {
			for j, other := range results {
				if other.Presence == bus.SequenceUnknown && (other.Answered || again && j > i) {
					o.again = append(o.again, other.Sequence)
				}
			}
			return
		}
	}
}

func (m *sessionRelays) streamStartedLocked(streamID string) {
	if _, known := m.streamStarts[streamID]; known || streamID == "" {
		return
	}
	if m.streamStarts == nil {
		m.streamStarts = map[string]uint64{}
	}
	m.lastStreamStart++
	m.streamStarts[streamID] = m.lastStreamStart
}

func (m *sessionRelays) presenceReadStarts() uint64 {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	return m.lastStreamStart
}

func (m *sessionRelays) presenceSweep(streamID string, firstSeq, since uint64) []uint64 {
	var owed []uint64
	var removed map[string]uint64
	m.framesMu.Lock()
	unseen := m.unseenLocked()
	for record := range m.records {
		if record.stream == streamID {
			record.streamRetired = false
		} else if m.streamStarts[record.stream] <= since {
			record.streamRetired = true
		}
		gone := func(id string) bool {
			return id != streamID && m.streamStarts[id] <= since && !record.stillFramesLocked(id)
		}
		for key, identity := range record.identities {
			if key.streamID != streamID {
				switch {
				case gone(key.streamID):
					m.dropAfterReceiptCheckLocked(record, identity)
				case identity.phase.completed() && m.streamStarts[key.streamID] <= since:
					m.dropRemovedLocked(record, identity)
				}
				continue
			}
			owes := owedNow(record, identity, unseen)
			switch {
			case key.seq < firstSeq:
				if m.removedLocked(record, identity, relayRemovalBelowFirst, owes) {
					removed = removedOf(removed, record.sessionID)
				}
			case owes && !identity.phase.acknowledged():
				owed = append(owed, key.seq)
			}
		}
		for id := range record.done {
			if gone(id) {
				delete(record.done, id)
			}
		}
		record.dropUnackedLocked(func(key relayIdentityKey) bool { return gone(key.streamID) })
		if len(record.unacked) > 0 {
			m.floorReadDueLocked(record)
		}
	}
	for id, start := range m.streamStarts {
		if id != streamID && start <= since {
			delete(m.streamStarts, id)
		}
	}
	m.framesMu.Unlock()
	m.expiredRemoved(removed)
	slices.Sort(owed)
	return slices.Compact(owed)
}

func (m *sessionRelays) presenceRemoved(streamID string, seq uint64) {
	key := relayIdentityKey{streamID: streamID, seq: seq}
	var removed map[string]uint64
	m.framesMu.Lock()
	var unseen map[*relayIdentity]bool
	for record := range m.records {
		identity := record.identities[key]
		if identity == nil {
			continue
		}
		if unseen == nil && identity.phase.settled() && !identity.phase.completed() {
			unseen = m.unseenLocked()
		}
		if m.removedLocked(record, identity, relayRemovalNotFound, owedNow(record, identity, unseen)) {
			removed = removedOf(removed, record.sessionID)
		}
		if len(record.unacked) > 0 {
			m.floorReadDueLocked(record)
		}
	}
	m.framesMu.Unlock()
	m.expiredRemoved(removed)
}

func removedOf(removed map[string]uint64, session string) map[string]uint64 {
	if removed == nil {
		removed = map[string]uint64{}
	}
	removed[session]++
	return removed
}

func (m *sessionRelays) expiredRemoved(removed map[string]uint64) {
	for session, n := range removed {
		m.outcomes().expired(session, expiryStreamRemoved, n)
	}
}

type heldStreamFront struct {
	streamID string
	firstSeq uint64
}

func (m *sessionRelays) holdStreamFront(streamID string, firstSeq uint64) {
	if m == nil || m.delivery == nil || streamID == "" {
		return
	}
	m.delivery.heldStream.Store(&heldStreamFront{streamID: streamID, firstSeq: firstSeq})
}
