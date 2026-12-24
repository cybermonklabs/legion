package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// fakePresence is the stream a presence row's observer reads (presenceReads): the state a row
// sets, the sequences it holds no message at, the reads that fail and how, and every sequence read.
type fakePresence struct {
	mu      sync.Mutex
	state   bus.StreamPresence
	missing map[uint64]bool
	fail    map[uint64]error
	reads   []uint64
}

func (f *fakePresence) StreamPresence(context.Context) (bus.StreamPresence, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.state, nil
}

func (f *fakePresence) StoredMessageExists(_ context.Context, seq uint64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads = append(f.reads, seq)
	if err := f.fail[seq]; err != nil {
		return false, err
	}
	return !f.missing[seq], nil
}

// set has the stream answer state from the next cycle on.
func (f *fakePresence) set(state bus.StreamPresence) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state = state
}

// remove has the stream hold no message at seq, or one again where removed is false.
func (f *fakePresence) remove(seq uint64, removed bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.missing[seq] = removed
}

// failRead has each read of seq fail with err, or answer again where err is nil.
func (f *fakePresence) failRead(seq uint64, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail[seq] = err
}

// takeReads is the sequences read since the last call, in the order they were read.
func (f *fakePresence) takeReads() []uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	reads := f.reads
	f.reads = nil
	return reads
}

// presenceRig is a presence observer over relays whose identity records the row fills itself
// (owe), on a fake stream (fakePresence), its cycles on a clock only the row moves (cycle). Its
// relays' delivery counts on met, and the gauges read the relays' records, as main wires them.
type presenceRig struct {
	relays *sessionRelays
	stream *fakePresence
	met    *metrics.Registry
	logs   *cmdtest.LockedBuffer
	fake   *clocktest.Fake
	// next is the moment of the observer's next cycle; runs is each session's run, which owns its
	// relay.
	next time.Time
	runs map[string]*relayRun
}

const presenceStream = "stream-presence"

// presenceStart is the moment a presence rig's clock starts at.
var presenceStart = time.Unix(1_800_000_000, 0)

// presenceStoredAt is when the stream stored the message a presence row's relay frames at seq: an
// hour before the rig's start, seq seconds in, so a lower sequence is older.
func presenceStoredAt(seq uint64) time.Time {
	return presenceStart.Add(-time.Hour).Add(time.Duration(seq) * time.Second)
}

func newPresenceRig(t *testing.T, state bus.StreamPresence) *presenceRig {
	t.Helper()
	met := metrics.New()
	outcomes := newDeliveryOutcomes(met)
	fake := clocktest.New(presenceStart)
	relays := &sessionRelays{delivery: &sessionDelivery{outcomes: outcomes}, clock: fake}
	outcomes.follow(relays)
	rig := &presenceRig{
		relays: relays,
		stream: &fakePresence{state: state, missing: map[uint64]bool{}, fail: map[uint64]error{}},
		met:    met,
		logs:   &cmdtest.LockedBuffer{},
		fake:   fake,
		runs:   map[string]*relayRun{},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := startPresenceObserver(ctx, relays, rig.stream, rig.fake, presenceInterval, logging.NewWithWriter("test", rig.logs))
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the presence observer to return", done)
	})
	rig.next = rig.fake.Now().Add(presenceInterval)
	rig.fake.AwaitArmedAt(t, "the presence observer's first cycle", rig.next)
	return rig
}

// owe has sessionID's relay frame the stored message at seq of streamID, recorded and counted as
// publishFrame records and counts a copy that went out (frameRecordedLocked, framePublished), and
// the session answer nothing: the message is owed.
func (r *presenceRig) owe(sessionID, streamID string, seqs ...uint64) {
	run := r.runs[sessionID]
	if run == nil {
		run = &relayRun{sessionID: sessionID}
		r.relays.relayFor(sessionID, nil, run, relayStartRegistration)
		r.runs[sessionID] = run
	}
	for _, seq := range seqs {
		frame := &relayFrame{run: run, streamID: streamID, streamSeq: seq, relay: run.relay}
		r.relays.framesMu.Lock()
		r.relays.frameRecordedLocked(frame, bus.SessionMessage{Subject: "notifications.agent." + sessionID, StreamSeq: seq, Delivered: 1, StoredAt: presenceStoredAt(seq)})
		r.relays.framesMu.Unlock()
		r.relays.framePublished(frame)
	}
}

// owedOf is the sequences sessionID's relay owes, sorted.
func (r *presenceRig) owedOf(sessionID string) []uint64 {
	r.relays.framesMu.Lock()
	defer r.relays.framesMu.Unlock()
	var owed []uint64
	for key, identity := range r.runs[sessionID].relay.identities {
		if identity.sends > 0 {
			owed = append(owed, key.seq)
		}
	}
	slices.Sort(owed)
	return owed
}

// cycle runs the observer's next cycle and returns once its work is done: the observer's ticker
// arms the cycle after it only then (clock.Ticker).
func (r *presenceRig) cycle(t *testing.T) {
	t.Helper()
	r.fake.Set(r.next)
	r.next = r.next.Add(presenceInterval)
	r.fake.AwaitArmedAt(t, "the presence observer's cycle after the one the row moved to", r.next)
}

// requireReads fails the row unless the cycles since the last call read exactly want, in order.
func (r *presenceRig) requireReads(t *testing.T, what string, want ...uint64) {
	t.Helper()
	if got := r.stream.takeReads(); !slices.Equal(got, want) {
		t.Fatalf("%s: the observer read %v, want %v", what, got, want)
	}
}

// requireRemoved fails the row unless the observer counted n stream_removed expiries in all.
func (r *presenceRig) requireRemoved(t *testing.T, n float64) {
	t.Helper()
	requireCounts(t, r.met, outcomeCounts{expirySeries(expiryStreamRemoved): n, outcomeSeries(outcomeExpired): n})
}

// seqsFrom is n stream sequences from first on.
func seqsFrom(first uint64, n int) []uint64 {
	seqs := make([]uint64, n)
	for i := range seqs {
		seqs[i] = first + uint64(i)
	}
	return seqs
}

// An owed message below the stream's first sequence was removed: it counts one stream_removed with
// no read of it, though the stream holds a hole the cycle reads for, and leaves both owed gauges;
// the owed message at or above the first sequence stays owed. A second cycle counts it no more.
func TestAnOwedIdentityBelowTheFirstSequenceExpiresWithNoRead(t *testing.T) {
	t.Parallel()
	rig := newPresenceRig(t, bus.StreamPresence{StreamID: presenceStream, FirstSeq: 7, NumDeleted: 1})
	const sessionID = "ses_presence_below"
	rig.owe(sessionID, presenceStream, 5, 8)
	rig.stream.remove(8, false)
	rig.cycle(t)
	rig.requireReads(t, "a cycle with one owed message below the first sequence", 8)
	rig.requireRemoved(t, 1)
	if owed := rig.owedOf(sessionID); !slices.Equal(owed, []uint64{8}) {
		t.Fatalf("after the cycle the relay owes %v, want 8 alone", owed)
	}
	// The oldest owed message is 8 now, the expired 5 being out of both owed gauges.
	requireCounts(t, rig.met, outcomeCounts{awaitingReceiptMetric: 1, owedSeries(recipientUnresponsive): rig.fake.Now().Sub(presenceStoredAt(8)).Seconds()})
	rig.cycle(t)
	rig.requireReads(t, "a second cycle over the same stream")
	rig.requireRemoved(t, 1)
}

// A stream with no message deleted from inside it (num_deleted 0) holds every owed message at or
// above its first sequence, since its age limit removes the oldest first and it discards new
// messages when full: a cycle reads none of them, and counts no expiry. The fake says the
// message at 8 is gone, which only a read would find.
func TestAStreamWithNoHoleCostsNoPresenceRead(t *testing.T) {
	t.Parallel()
	rig := newPresenceRig(t, bus.StreamPresence{StreamID: presenceStream, FirstSeq: 7})
	rig.owe("ses_presence_no_hole", presenceStream, 7, 8)
	rig.stream.remove(8, true)
	rig.cycle(t)
	rig.requireReads(t, "a cycle over a stream with no hole")
	rig.requireRemoved(t, 0)
	requireCounts(t, rig.met, outcomeCounts{presenceBacklogMetric: 0, awaitingReceiptMetric: 2})
}

// A DeleteMsg inside the stream raises num_deleted, with the first sequence where it was: the
// cycle reads each owed message at or above the first sequence once, oldest first, and the one the
// stream no longer holds counts one stream_removed and leaves both owed gauges. A late copy of it
// is no owed message, so the reads after the next hole leave it out and count it no second time.
func TestAnInteriorOwedSequenceRemovedFromTheStreamExpiresOnce(t *testing.T) {
	t.Parallel()
	rig := newPresenceRig(t, bus.StreamPresence{StreamID: presenceStream, FirstSeq: 7})
	const sessionID = "ses_presence_interior"
	rig.owe(sessionID, presenceStream, 7, 8, 9)
	rig.cycle(t)
	rig.requireReads(t, "a cycle before the hole")
	rig.stream.remove(8, true)
	rig.stream.set(bus.StreamPresence{StreamID: presenceStream, FirstSeq: 7, NumDeleted: 1})
	rig.cycle(t)
	rig.requireReads(t, "the cycle after the hole", 7, 8, 9)
	rig.requireRemoved(t, 1)
	if owed := rig.owedOf(sessionID); !slices.Equal(owed, []uint64{7, 9}) {
		t.Fatalf("after the removal the relay owes %v, want 7 and 9", owed)
	}
	requireCounts(t, rig.met, outcomeCounts{awaitingReceiptMetric: 2})

	// A copy of the removed message the relay framed after the removal, as a pull's buffer can
	// hand it, finds the message settled.
	rig.owe(sessionID, presenceStream, 8)
	rig.stream.set(bus.StreamPresence{StreamID: presenceStream, FirstSeq: 7, NumDeleted: 2})
	rig.cycle(t)
	rig.requireReads(t, "the cycle after a second hole", 7, 9)
	rig.requireRemoved(t, 1)
}

// A stream whose first sequence and num_deleted are as the last cycle read them, which read every
// owed message present, is read no more: the next cycle reads nothing.
func TestAnUnchangedStreamIsNotReadAgain(t *testing.T) {
	t.Parallel()
	rig := newPresenceRig(t, bus.StreamPresence{StreamID: presenceStream, FirstSeq: 7, NumDeleted: 1})
	rig.owe("ses_presence_unchanged", presenceStream, 7, 8)
	rig.cycle(t)
	rig.requireReads(t, "the first cycle over a stream with a hole", 7, 8)
	rig.cycle(t)
	rig.requireReads(t, "a cycle over the stream unchanged")
	rig.requireRemoved(t, 0)
}

// A first sequence that moved while num_deleted is above 0 has every owed message read again: the
// stream changed since the reads that found them present.
func TestAMovedFirstSequenceReadsTheOwedIdentitiesAgain(t *testing.T) {
	t.Parallel()
	rig := newPresenceRig(t, bus.StreamPresence{StreamID: presenceStream, FirstSeq: 5, NumDeleted: 1})
	rig.owe("ses_presence_moved", presenceStream, 7, 8, 9)
	rig.cycle(t)
	rig.requireReads(t, "the first cycle", 7, 8, 9)
	rig.cycle(t)
	rig.requireReads(t, "a cycle over the stream unchanged")
	rig.stream.set(bus.StreamPresence{StreamID: presenceStream, FirstSeq: 6, NumDeleted: 1})
	rig.cycle(t)
	rig.requireReads(t, "the cycle after the first sequence moved", 7, 8, 9)
	rig.requireRemoved(t, 0)
}

// A cycle reads at most presenceReadLimit owed messages, the oldest first, and serves how many it
// left as the backlog gauge; the next cycle reads the rest, and no message is dropped.
func TestPresenceReadsAreBoundedAndNoneIsDropped(t *testing.T) {
	t.Parallel()
	rig := newPresenceRig(t, bus.StreamPresence{StreamID: presenceStream, FirstSeq: 1, NumDeleted: 1})
	owed := seqsFrom(1, 300)
	rig.owe("ses_presence_bounded", presenceStream, owed...)
	rig.stream.remove(300, true)
	rig.cycle(t)
	rig.requireReads(t, "the first cycle", owed[:presenceReadLimit]...)
	requireCounts(t, rig.met, outcomeCounts{presenceBacklogMetric: 44})
	rig.requireRemoved(t, 0)
	rig.cycle(t)
	rig.requireReads(t, "the next cycle", owed[presenceReadLimit:]...)
	requireCounts(t, rig.met, outcomeCounts{presenceBacklogMetric: 0})
	rig.requireRemoved(t, 1)
}

// A read that times out or that the server refuses proves nothing: the message counts no expiry and
// stays queued, with the owed messages after it, and one WARN names the failure. The cycle after
// it reads the message again, and finds it removed.
func TestAFailedPresenceReadDoesNotExpireAnOwedMessage(t *testing.T) {
	t.Parallel()
	for _, failure := range []struct {
		name string
		err  error
	}{
		{"a read that timed out", fmt.Errorf("bus: the stored-message read did not answer: %w", natsgo.ErrTimeout)},
		{"a read the server refused", fmt.Errorf("bus: read the stored message: %w", bus.ErrPublishDenied)},
	} {
		t.Run(failure.name, func(t *testing.T) {
			t.Parallel()
			rig := newPresenceRig(t, bus.StreamPresence{StreamID: presenceStream, FirstSeq: 7, NumDeleted: 1})
			rig.owe("ses_presence_failed", presenceStream, 7, 8)
			rig.stream.remove(7, true)
			rig.stream.failRead(7, failure.err)
			rig.cycle(t)
			rig.requireReads(t, "the cycle whose read fails", 7)
			rig.requireRemoved(t, 0)
			requireCounts(t, rig.met, outcomeCounts{presenceBacklogMetric: 2, awaitingReceiptMetric: 2})
			const warned = "presence observer could not read an owed message; it and the owed messages after it wait for the next cycle"
			if lines := linesIn(rig.logs.String(), warned, map[string]any{"stream_seq": float64(7), "error": failure.err.Error()}); len(lines) != 1 {
				t.Fatalf("the failed read wrote %d lines naming it, want one WARN:\n%s", len(lines), rig.logs.String())
			}
			rig.stream.failRead(7, nil)
			rig.cycle(t)
			rig.requireReads(t, "the cycle after the failure", 7, 8)
			rig.requireRemoved(t, 1)
			requireCounts(t, rig.met, outcomeCounts{presenceBacklogMetric: 0})
		})
	}
}

// Two sessions owed one stored message cost one read of it, and its removal counts one
// stream_removed for each session's owed copy.
func TestPresenceReadsAreSharedAcrossSessions(t *testing.T) {
	t.Parallel()
	rig := newPresenceRig(t, bus.StreamPresence{StreamID: presenceStream, FirstSeq: 7, NumDeleted: 1})
	rig.owe("ses_presence_shared_a", presenceStream, 7)
	rig.owe("ses_presence_shared_b", presenceStream, 7)
	rig.stream.remove(7, true)
	rig.cycle(t)
	rig.requireReads(t, "a cycle over one message two sessions owe", 7)
	rig.requireRemoved(t, 2)
	requireCounts(t, rig.met, outcomeCounts{awaitingReceiptMetric: 0})
}

// A new stream identity, the stream made again, retires every owed message and done range of the
// old stream's, with no expiry and no read: none of the new stream's messages is the old one's.
func TestANewStreamRetiresTheOldStreamsIdentities(t *testing.T) {
	t.Parallel()
	rig := newPresenceRig(t, bus.StreamPresence{StreamID: presenceStream, FirstSeq: 1, NumDeleted: 1})
	const sessionID = "ses_presence_new_stream"
	rig.owe(sessionID, presenceStream, 7, 8)
	rig.cycle(t)
	rig.requireReads(t, "the cycle over the old stream", 7, 8)
	rig.stream.set(bus.StreamPresence{StreamID: "stream-made-again", FirstSeq: 1, NumDeleted: 1})
	rig.cycle(t)
	rig.requireReads(t, "the cycle over the new stream")
	rig.requireRemoved(t, 0)
	if owed := rig.owedOf(sessionID); len(owed) != 0 {
		t.Fatalf("after the new stream the relay owes %v, want nothing", owed)
	}
	requireCounts(t, rig.met, outcomeCounts{awaitingReceiptMetric: 0, owedSeries(recipientUnresponsive): 0})
}

// TestTheHeldFirstSequenceFollowsTheStreamWithNoRegistration runs the listener's presence observer
// on a clocktest.Fake over the listener's own reads of the stream (streamPresenceReads), and
// registers no session at all. The observer's first cycle, one presenceInterval in, leaves the
// listener holding the stream's identity and first sequence. A purge then raises the stream's first
// sequence: the held value stands until the clock moves one more presenceInterval, and the cycle at
// that tick holds the new first sequence, so the listener holds it within 60 seconds of the change
// on the observer's clock with no registration to read it. Last, the stream is made again under a
// fresh identity (recreateStream), and the cycle at the next tick holds that identity with the new
// stream's first sequence.
func TestTheHeldFirstSequenceFollowsTheStreamWithNoRegistration(t *testing.T) {
	t.Parallel()
	const subject = "notifications.team.presence-held"
	rig := newRelayRig(t)
	fake := clocktest.New(time.Now())
	ctx, cancel := context.WithCancel(context.Background())
	reads := streamPresenceReads{consumers: rig.deps.consumers.consumers, client: rig.harness.client}
	done := startPresenceObserver(ctx, rig.relays, reads, fake, presenceInterval, logging.NewWithWriter("test", io.Discard))
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the presence observer to return", done)
	})
	held := func() heldStreamFront {
		if front := rig.deps.consumers.heldStream.Load(); front != nil {
			return *front
		}
		return heldStreamFront{}
	}
	// cycle moves the clock to the observer's next tick and returns once that tick's cycle has
	// ended, which the observer marks by arming the tick after it.
	cycle := func(what string) {
		next := fake.Now().Add(presenceInterval)
		fake.AwaitArmedAt(t, what+" to be armed", next)
		fake.Advance(presenceInterval)
		fake.AwaitArmedAt(t, what+" to end", next.Add(presenceInterval))
	}
	stream := rig.streamID(t)
	stored := rig.store(t, subject)
	if front := held(); front != (heldStreamFront{}) {
		t.Fatalf("the listener holds %+v before the observer's first cycle, want nothing", front)
	}
	cycle("the presence observer's first cycle")
	before := held()
	if before.streamID != stream || before.firstSeq == 0 || before.firstSeq > stored {
		t.Fatalf("after the observer's first cycle the listener holds %+v, want stream %s at a first sequence from 1 to %d", before, stream, stored)
	}

	rig.store(t, subject)
	kept := rig.store(t, subject)
	if err := rig.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: kept}); err != nil {
		t.Fatalf("purge the stream below %d: %v", kept, err)
	}
	if front := held(); front != before {
		t.Fatalf("the listener holds %+v after the purge and before the observer's next cycle, want %+v", front, before)
	}
	cycle("the presence observer's cycle after the purge")
	if front := held(); front.streamID != stream || front.firstSeq != kept {
		t.Fatalf("the observer's cycle one presenceInterval after the purge left the listener holding %+v, want stream %s at first sequence %d", front, stream, kept)
	}

	recreateStream(t, rig.harness.client, false)
	remade := rig.streamID(t)
	restarted := rig.store(t, subject)
	cycle("the presence observer's cycle after the stream was made again")
	info, err := rig.harness.client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the remade stream's state: %v", err)
	}
	first := info.State.FirstSeq
	if first == 0 || first > restarted {
		t.Fatalf("the remade stream holds first sequence %d, want one from 1 to %d, the sequence the row stored at", first, restarted)
	}
	if front := held(); front.streamID != remade || front.firstSeq != first {
		t.Errorf("the observer's cycle one presenceInterval after the stream was made again under %s left the listener holding %+v, want that identity at the stream's first sequence %d", remade, front, first)
	}
}
