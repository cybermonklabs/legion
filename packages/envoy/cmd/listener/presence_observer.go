// The presence observer (docs/architecture.md, "The presence observer"): one for each listener,
// which finds the owed messages the stream removed, framed copies the session saw no completion
// for, and counts each once as expired under stream_removed. It judges a message by its stored
// sequence, not only by the stream's first sequence, so a copy a DeleteMsg removed from inside the
// stream counts too. It changes no acknowledgement: it reads the stream and the relays' identity
// records (delivery_identity.go), and lets go of the identities it proves removed. Its read of the
// stream's state, the first read of each cycle, also gives the listener the stream's identity and
// first sequence it holds (heldStreamFront), held as soon as that read answers, which decides an
// unchanged heartbeat's delivery.gap for a resume point whose next sequence is below that first
// sequence (sessionDelivery.heldResumeGap).

package main

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/logging"
)

// presenceInterval is how often the presence observer runs a cycle: once a minute, so the
// per-minute readings of the expiry series see a removal.
const presenceInterval = 60 * time.Second

// presenceIntervalBuild is a test build's presence interval, as time.ParseDuration reads it, which
// a test that runs the listener's binary sets with -ldflags "-X main.presenceIntervalBuild=<d>",
// so a removal counts within its run. The observation build steps the observer on its controlled
// clock instead (presenceClock). It is empty in every other build, which keeps presenceInterval.
var presenceIntervalBuild string

// listenerPresenceInterval is presenceIntervalBuild when a build set it, and presenceInterval
// otherwise. A build that set it to no positive duration stops at package init.
var listenerPresenceInterval = listenerBuildDuration("presenceIntervalBuild", presenceIntervalBuild, presenceInterval)

// presenceReadLimit is how many owed messages one cycle reads at most. The rest wait for the next
// cycle, oldest first, and the backlog gauge serves how many wait: nothing is dropped.
const presenceReadLimit = 256

// presenceReads is what the presence observer reads of the stream: its state, once a cycle
// (bus.SessionConsumers.StreamPresence, the stream read the relays' starts share), and whether it
// still holds one stored sequence (bus.Client.StoredMessageExists).
type presenceReads interface {
	StreamPresence(ctx context.Context) (bus.StreamPresence, error)
	StoredMessageExists(ctx context.Context, seq uint64) (bool, error)
}

// streamPresenceReads is the listener's presenceReads: the stream's state through the session
// consumers, and a stored message's presence through the main connection, whose grant holds the
// notification stream's message get.
type streamPresenceReads struct {
	consumers *bus.SessionConsumers
	client    *bus.Client
}

func (r streamPresenceReads) StreamPresence(ctx context.Context) (bus.StreamPresence, error) {
	return r.consumers.StreamPresence(ctx)
}

func (r streamPresenceReads) StoredMessageExists(ctx context.Context, seq uint64) (bool, error) {
	return r.client.StoredMessageExists(ctx, seq)
}

// presenceObserver runs the presence cycles of one listener's relays. Only its own goroutine
// reads or writes its fields after it starts.
type presenceObserver struct {
	relays *sessionRelays
	reads  presenceReads
	logger *logging.Logger
	// state is the stream state the last cycle read; present is the owed sequences a read of it
	// found in the stream since the stream's identity, first sequence or num_deleted last
	// changed, which no cycle reads again until one of them changes.
	state   bus.StreamPresence
	present map[uint64]struct{}
}

// startPresenceObserver starts the presence observer of relays, reading the stream through reads,
// with a cycle every interval on clk, until ctx ends; done is closed once it has returned.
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

// cycle is one presence cycle. It reads the stream's state once and holds the identity and first
// sequence that read gives as the listener's (sessionRelays.holdStreamFront), then:
//
//  1. An owed message below the first sequence was removed: it counts one stream_removed, with no
//     message read.
//  2. With num_deleted at 0, every owed message at or above the first sequence is present, and the
//     cycle reads nothing more.
//  3. With num_deleted above 0, it reads each owed message at or above the first sequence that no
//     read found present since the stream's identity, first sequence or num_deleted last changed,
//     one exact read of its sequence for every relay that owes it, oldest first, at most
//     presenceReadLimit; the rest wait for the next cycle, and the backlog gauge serves how many.
//  4. A read that finds no message proves the removal: one stream_removed for each relay's
//     identity of it, which is settled, out of both owed gauges, so a late copy counts no second
//     expiry. A read that fails proves nothing: the message stays queued, with those after it, and
//     one WARN names the failure.
//  5. An identity of another stream than the one read is retired, with no expiry: the stream was
//     made again, and none of its messages is the old one's.
//
// A cycle whose state read fails judges nothing, and one WARN names the failure. A cycle that
// ctx ended writes no line: the listener is stopping.
func (o *presenceObserver) cycle(ctx context.Context) {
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
		o.state = state
		clear(o.present)
	}
	owed := o.relays.presenceSweep(state.StreamID, state.FirstSeq)
	// Only an owed sequence is kept as read present, so the set holds no more than the relays owe.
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
	read := 0
	for _, seq := range queue[:min(len(queue), presenceReadLimit)] {
		exists, err := o.reads.StoredMessageExists(ctx, seq)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			o.logger.Warn("presence observer could not read an owed message; it and the owed messages after it wait for the next cycle",
				slog.Uint64("stream_seq", seq), slog.Int("waiting", len(queue)-read), slog.String("error", err.Error()))
			break
		}
		read++
		if exists {
			o.present[seq] = struct{}{}
			continue
		}
		o.relays.presenceRemoved(state.StreamID, seq)
	}
	o.relays.outcomes().presenceBacklog(len(queue) - read)
}

// presenceSweep applies a presence cycle's state, streamID and firstSeq, to every relay's record,
// and answers the sequences, sorted and each once, of the owed messages left to judge: those at
// or above firstSeq on streamID. An owed message is a stored message a relay framed and saw no
// completion for. One below firstSeq was removed, and counts one stream_removed, settled; every
// identity and done range of another stream retires, with no expiry. Each session's removed
// messages are one expiry of its own, so each session has its line.
func (m *sessionRelays) presenceSweep(streamID string, firstSeq uint64) []uint64 {
	var owed []uint64
	var removed map[string]uint64
	m.framesMu.Lock()
	for record := range m.records {
		for key, identity := range record.identities {
			switch {
			case key.streamID != streamID:
				m.retireLocked(record, identity)
			case identity.sends == 0:
				// Refused, and never framed: no copy of it is owed.
			case key.seq < firstSeq:
				m.settleLocked(record, identity)
				removed = removedOf(removed, record.sessionID)
			default:
				owed = append(owed, key.seq)
			}
		}
		for id := range record.done {
			if id != streamID {
				delete(record.done, id)
			}
		}
	}
	m.framesMu.Unlock()
	m.expiredRemoved(removed)
	slices.Sort(owed)
	return slices.Compact(owed)
}

// presenceRemoved is a presence read that found no message at seq on streamID: every relay's
// owed identity of it counts one stream_removed for its session, settled.
func (m *sessionRelays) presenceRemoved(streamID string, seq uint64) {
	key := relayIdentityKey{streamID: streamID, seq: seq}
	var removed map[string]uint64
	m.framesMu.Lock()
	for record := range m.records {
		if identity := record.identities[key]; identity != nil && identity.sends > 0 {
			m.settleLocked(record, identity)
			removed = removedOf(removed, record.sessionID)
		}
	}
	m.framesMu.Unlock()
	m.expiredRemoved(removed)
}

// removedOf is removed with one more message of session, made at its first.
func removedOf(removed map[string]uint64, session string) map[string]uint64 {
	if removed == nil {
		removed = map[string]uint64{}
	}
	removed[session]++
	return removed
}

// expiredRemoved counts each session's removed messages as one stream_removed expiry of its own.
func (m *sessionRelays) expiredRemoved(removed map[string]uint64) {
	for session, n := range removed {
		m.outcomes().expired(session, expiryStreamRemoved, n)
	}
}

// heldStreamFront is the stream's identity and the first sequence it held as the presence
// observer's last successful read found them (presenceObserver.cycle), one pair for the listener.
type heldStreamFront struct {
	streamID string
	firstSeq uint64
}

// holdStreamFront keeps streamID and firstSeq, a presence cycle's read of the stream, as the pair
// the listener holds (sessionDelivery.heldStream), which sessionDelivery.heldResumeGap reads.
func (m *sessionRelays) holdStreamFront(streamID string, firstSeq uint64) {
	if m == nil || m.delivery == nil || streamID == "" {
		return
	}
	m.delivery.heldStream.Store(&heldStreamFront{streamID: streamID, firstSeq: firstSeq})
}
