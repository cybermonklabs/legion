package main

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
)

const presenceInterval = 60 * time.Second

var presenceIntervalBuild string

var listenerPresenceInterval = listenerBuildDuration("presenceIntervalBuild", presenceIntervalBuild, presenceInterval)

const presenceReadLimit = 256

type presenceReads interface {
	StreamPresence(ctx context.Context) (bus.StreamPresence, error)
	ReadSequencePresence(ctx context.Context, binding bus.SequenceBinding, targets []bus.SequenceTarget) []bus.SequenceResult
}

type streamPresenceReads struct {
	consumers *bus.SessionConsumers
	client    *bus.Client
}

func (r streamPresenceReads) StreamPresence(ctx context.Context) (bus.StreamPresence, error) {
	return r.consumers.StreamPresence(ctx)
}

func (r streamPresenceReads) ReadSequencePresence(ctx context.Context, binding bus.SequenceBinding, targets []bus.SequenceTarget) []bus.SequenceResult {
	return r.client.ReadSequencePresence(ctx, binding, targets)
}

type presenceObserver struct {
	relays  *sessionRelays
	reads   presenceReads
	logger  *logging.Logger
	state   bus.StreamPresence
	present map[uint64]struct{}
	readTo  uint64
}

func startPresenceObserver(ctx context.Context, relays *sessionRelays, reads presenceReads, clk clock.Clock, interval time.Duration, logger *logging.Logger) (done <-chan struct{}) {
	o := &presenceObserver{relays: relays, reads: reads, logger: logger, present: map[uint64]struct{}{}}
	ended := make(chan struct{})
	ticks := clock.NewTicker(clk, interval, false)
	go func() {
		defer close(ended)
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
			o.readTo = 0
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
	if state.NumDeleted == 0 {
		o.relays.outcomes().presenceBacklog(0)
		return
	}
	queue := slices.DeleteFunc(owed, func(seq uint64) bool {
		_, present := o.present[seq]
		return present
	})
	if len(queue) == 0 {
		o.relays.outcomes().presenceBacklog(0)
		return
	}
	next, _ := slices.BinarySearch(queue, o.readTo+1)
	queue = slices.Concat(queue[next:], queue[:next])
	targets := make([]bus.SequenceTarget, min(len(queue), presenceReadLimit))
	for i := range targets {
		targets[i].Sequence = queue[i]
	}
	results := o.reads.ReadSequencePresence(ctx, bus.SequenceBinding{StreamID: state.StreamID}, targets)
	o.readTo = targets[len(targets)-1].Sequence
	if cut := slices.IndexFunc(results, func(result bus.SequenceResult) bool { return !result.Answered }); cut >= 0 {
		o.readTo = results[cut].Sequence
	}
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
		o.logger.Warn("presence observer could not resolve an owed message; unresolved messages wait for the next cycle",
			slog.Uint64("stream_seq", unresolved.Sequence), slog.Int("waiting", waiting), slog.String("error", unresolved.Err.Error()))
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
	removed := 0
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
					removed++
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
	m.outcomes().expired(expiryStreamRemoved, uint64(removed))
	slices.Sort(owed)
	return slices.Compact(owed)
}

func (m *sessionRelays) presenceRemoved(streamID string, seq uint64) {
	key := relayIdentityKey{streamID: streamID, seq: seq}
	removed := 0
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
			removed++
		}
		if len(record.unacked) > 0 {
			m.floorReadDueLocked(record)
		}
	}
	m.framesMu.Unlock()
	m.outcomes().expired(expiryStreamRemoved, uint64(removed))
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
