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
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

type fakePresence struct {
	mu      sync.Mutex
	state   bus.StreamPresence
	missing map[uint64]bool
	fail    map[uint64]error
	holds   map[uint64]presenceHold
	reads   []uint64
	during  func()
}

type presenceHold struct {
	reached, release chan struct{}
}

func (f *fakePresence) StreamPresence(context.Context) (bus.StreamPresence, error) {
	f.mu.Lock()
	state, during := f.state, f.during
	f.mu.Unlock()
	if during != nil {
		during()
	}
	return state, nil
}

func (f *fakePresence) StoredMessageExists(_ context.Context, seq uint64) (bool, error) {
	f.mu.Lock()
	f.reads = append(f.reads, seq)
	hold, held := f.holds[seq]
	f.mu.Unlock()
	if held {
		close(hold.reached)
		<-hold.release
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fail[seq]; err != nil {
		return false, err
	}
	return !f.missing[seq], nil
}

func (f *fakePresence) hold(seq uint64) presenceHold {
	f.mu.Lock()
	defer f.mu.Unlock()
	hold := presenceHold{reached: make(chan struct{}), release: make(chan struct{})}
	if f.holds == nil {
		f.holds = map[uint64]presenceHold{}
	}
	f.holds[seq] = hold
	return hold
}

func (f *fakePresence) set(state bus.StreamPresence) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state = state
}

func (f *fakePresence) remove(seq uint64, removed bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.missing[seq] = removed
}

func (f *fakePresence) failRead(seq uint64, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail[seq] = err
}

func (f *fakePresence) takeReads() []uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	reads := f.reads
	f.reads = nil
	return reads
}

type presenceRig struct {
	relays *sessionRelays
	stream *fakePresence
	met    *metrics.Registry
	logs   *cmdtest.LockedBuffer
	fake   *clocktest.Fake
	next   time.Time
	runs   map[string]*relayRun
}

const presenceStream = "stream-presence"

var presenceStart = time.Unix(1_800_000_000, 0)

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

func (r *presenceRig) owe(sessionID, streamID string, seqs ...uint64) {
	run := r.runs[sessionID]
	if run == nil {
		run = &relayRun{sessionID: sessionID}
		r.relays.relayFor(sessionID, nil, run, relayStartRegistration)
		r.relays.relayStarted(run, bus.SessionConsumerStart{StreamID: streamID, CreatedAt: presenceStart})
		r.runs[sessionID] = run
	}
	for _, seq := range seqs {
		frame := &relayFrame{run: run, streamID: streamID, streamSeq: seq, relay: run.relay, whole: &relayToken{}}
		r.relays.framesMu.Lock()
		r.relays.frameRecordedLocked(frame, bus.SessionMessage{Subject: "notifications.agent." + sessionID, StreamSeq: seq, Delivered: 1, StoredAt: presenceStoredAt(seq)})
		r.relays.framesMu.Unlock()
		r.relays.framePublished(frame, true)
	}
}

func (r *presenceRig) acknowledge(sessionID, streamID string, seqs ...uint64) {
	r.owe(sessionID, streamID, seqs...)
	for _, seq := range seqs {
		held := r.relays.messageHeld(r.runs[sessionID], streamID, seq)
		r.relays.framesMu.Lock()
		r.relays.receivedLocked(&relayToken{state: relayTokenPublished}, held.record, held.identity)
		r.relays.framesMu.Unlock()
		r.relays.acknowledged(held)
	}
}

func (r *presenceRig) owedOf(sessionID string) []uint64 {
	r.relays.framesMu.Lock()
	defer r.relays.framesMu.Unlock()
	var owed []uint64
	for key, identity := range r.runs[sessionID].relay.identities {
		if identity.sends > 0 && !r.runs[sessionID].relay.replacedLocked(identity) {
			owed = append(owed, key.seq)
		}
	}
	slices.Sort(owed)
	return owed
}

func (r *presenceRig) cycle(t *testing.T) {
	t.Helper()
	r.fake.Set(r.next)
	r.next = r.next.Add(presenceInterval)
	r.fake.AwaitArmedAt(t, "the presence observer's cycle after the one the row moved to", r.next)
}

func (r *presenceRig) requireReads(t *testing.T, what string, want ...uint64) {
	t.Helper()
	if got := r.stream.takeReads(); !slices.Equal(got, want) {
		t.Fatalf("%s: the observer read %v, want %v", what, got, want)
	}
}

func (r *presenceRig) requireRemoved(t *testing.T, n float64) {
	t.Helper()
	requireCounts(t, r.met, outcomeCounts{expirySeries(expiryStreamRemoved): n, outcomeSeries(outcomeExpired): n})
}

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

// TestInterestRetentionCostsNoPresenceRead counts the observer's reads of single owed messages
// under interest retention, where acknowledgements leave holes inside the stream and num_deleted
// changes from one cycle to the next: no cycle reads one, though 300 are owed and the fake says the
// one at 8 is gone. The owed message a DeleteMsg removed (8) counts stream_removed only once the
// first sequence passes it, as the one below the first sequence (5) does at the first cycle, with
// no read. Its control is the observer that reads under interest
// retention as under limits retention: it reads presenceReadLimit owed messages at every cycle
// whose num_deleted or first sequence changed.
func TestInterestRetentionCostsNoPresenceRead(t *testing.T) {
	t.Parallel()
	rig := newPresenceRig(t, bus.StreamPresence{StreamID: presenceStream, FirstSeq: 7, NumDeleted: 40, Interest: true})
	const sessionID = "ses_presence_interest"
	rig.owe(sessionID, presenceStream, 5)
	rig.owe(sessionID, presenceStream, seqsFrom(7, 300)...)
	rig.stream.remove(8, true)
	type cycleCount struct {
		reads   int
		removed float64
	}
	var got []cycleCount
	for _, state := range []bus.StreamPresence{
		{StreamID: presenceStream, FirstSeq: 7, NumDeleted: 40, Interest: true},
		{StreamID: presenceStream, FirstSeq: 7, NumDeleted: 41, Interest: true},
		{StreamID: presenceStream, FirstSeq: 9, NumDeleted: 12, Interest: true},
	} {
		rig.stream.set(state)
		rig.cycle(t)
		got = append(got, cycleCount{len(rig.stream.takeReads()), seriesValue(t, rig.met, expirySeries(expiryStreamRemoved))})
	}
	if want := []cycleCount{{0, 1}, {0, 1}, {0, 3}}; !slices.Equal(got, want) {
		t.Fatalf("under interest retention the observer's reads of single owed messages and the stream_removed total, cycle by cycle, were %+v, want %+v", got, want)
	}
	if owed := rig.owedOf(sessionID); !slices.Equal(owed, seqsFrom(9, 298)) {
		t.Fatalf("after the first sequence passed 8 the relay owes %d messages from %v, want the 298 from 9", len(owed), owed[:min(len(owed), 1)])
	}
	requireCounts(t, rig.met, outcomeCounts{presenceBacklogMetric: 0})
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

	rig.owe(sessionID, presenceStream, 8)
	rig.stream.set(bus.StreamPresence{StreamID: presenceStream, FirstSeq: 7, NumDeleted: 2})
	rig.cycle(t)
	rig.requireReads(t, "the cycle after a second hole", 7, 9)
	rig.requireRemoved(t, 1)
}

// The cycle applies each removal it proves at that read, before it reads the next owed message: a
// done to the removed message that reaches the relay while a later read is under way meets a
// message the stream already removed, so the removal counts one stream_removed and the done no
// completion. Control: the removals applied after the cycle's last read let the done count the
// completion first, and the removal then counts nothing.
func TestARemovalProvedAtItsReadCountsThoughTheMessageCompletesDuringALaterRead(t *testing.T) {
	t.Parallel()
	rig := newPresenceRig(t, bus.StreamPresence{StreamID: presenceStream, FirstSeq: 7, NumDeleted: 1})
	const sessionID = "ses_presence_at_read"
	rig.owe(sessionID, presenceStream, 7, 8)
	rig.stream.remove(7, true)
	held := rig.stream.hold(8)
	rig.fake.Set(rig.next)
	rig.next = rig.next.Add(presenceInterval)
	testwait.Receive(t, "the observer's read of the later owed message", held.reached)
	rig.relays.framesMu.Lock()
	record := rig.runs[sessionID].relay
	rig.relays.replyCountedLocked(&relayToken{}, record, record.identities[relayIdentityKey{streamID: presenceStream, seq: 7}], bus.RelayReplyDone, true, false, false, "")
	rig.relays.framesMu.Unlock()
	close(held.release)
	rig.fake.AwaitArmedAt(t, "the presence observer's cycle after the held read", rig.next)
	rig.requireReads(t, "the cycle", 7, 8)
	rig.requireRemoved(t, 1)
	requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): 0})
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

// A read of a message the relay acknowledged counts nothing (removedLocked), so such a message stays
// in both owed gauges while a client entry of it is open, but out of the exact reads. More than
// presenceReadLimit acknowledged messages whose entries are open lie ahead of one unacknowledged
// message the stream removed, and the first cycle reads that one alone and counts its
// stream_removed. Control: a queue of every owed message spends the cycle's reads on the
// acknowledged ones, oldest first, and never reaches the removed one.
func TestAcknowledgedOwedMessagesTakeNoPresenceRead(t *testing.T) {
	t.Parallel()
	rig := newPresenceRig(t, bus.StreamPresence{StreamID: presenceStream, FirstSeq: 1, NumDeleted: 1})
	const sessionID = "ses_presence_acknowledged"
	acknowledged := seqsFrom(1, presenceReadLimit+44)
	removed := uint64(len(acknowledged) + 1)
	rig.owe(sessionID, presenceStream, append(slices.Clone(acknowledged), removed)...)
	run := rig.runs[sessionID]
	for _, seq := range acknowledged {
		rig.relays.framesMu.Lock()
		record := run.relay
		identity := record.identities[relayIdentityKey{streamID: presenceStream, seq: seq}]
		rig.relays.replyCountedLocked(&relayToken{state: relayTokenPublished}, record, identity, bus.RelayReplyReceived, true, false, false, "")
		rig.relays.framesMu.Unlock()
		rig.relays.acknowledged(rig.relays.messageHeld(run, presenceStream, seq))
	}
	rig.stream.remove(removed, true)
	rig.cycle(t)
	rig.requireRemoved(t, 1)
	rig.requireReads(t, "a cycle with acknowledged owed messages ahead of a removed one", removed)
	requireCounts(t, rig.met, outcomeCounts{
		presenceBacklogMetric: 0, awaitingReceiptMetric: 0,
		owedSeries(recipientUnresponsive): rig.fake.Now().Sub(presenceStoredAt(1)).Seconds(),
	})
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

// A new stream identity, the stream made again, retires every owed message of the old stream's, with
// no expiry and no read: none of the new stream's messages is the old one's. The old stream's done
// sequences stay for the copies the relay's run can still frame, and go at the relay's start on the
// new stream.
func TestANewStreamRetiresTheOldStreamsIdentities(t *testing.T) {
	t.Parallel()
	rig := newPresenceRig(t, bus.StreamPresence{StreamID: presenceStream, FirstSeq: 1, NumDeleted: 1})
	const sessionID = "ses_presence_new_stream"
	rig.owe(sessionID, presenceStream, 7, 8)
	rig.cycle(t)
	rig.requireReads(t, "the cycle over the old stream", 7, 8)
	rig.relays.acknowledged(rig.relays.messageHeld(rig.runs[sessionID], presenceStream, 8))
	rig.stream.set(bus.StreamPresence{StreamID: "stream-made-again", FirstSeq: 1, NumDeleted: 1})
	rig.cycle(t)
	rig.requireReads(t, "the cycle over the new stream")
	rig.requireRemoved(t, 0)
	if owed := rig.owedOf(sessionID); len(owed) != 0 {
		t.Fatalf("after the new stream the relay owes %v, want nothing", owed)
	}
	requireCounts(t, rig.met, outcomeCounts{awaitingReceiptMetric: 0, owedSeries(recipientUnresponsive): 0})
	run := rig.runs[sessionID]
	kept := func() bool {
		rig.relays.framesMu.Lock()
		defer rig.relays.framesMu.Unlock()
		done := run.relay.done[presenceStream]
		return done != nil && done.contains(8)
	}
	if !kept() {
		t.Error("the new stream took the done sequence of the settled message, so a copy of it still in the run's pull would count as a new message")
	}
	rig.owe(sessionID, presenceStream, 9)
	if owed := rig.owedOf(sessionID); len(owed) != 0 {
		t.Errorf("a first copy of an old stream's message, framed after the new stream was read, is owed: %v, want nothing", owed)
	}
	requireCounts(t, rig.met, outcomeCounts{awaitingReceiptMetric: 0, owedSeries(recipientUnresponsive): 0})
	rig.relays.relayStarted(run, bus.SessionConsumerStart{StreamID: "stream-made-again", CreatedAt: presenceStart})
	if kept() {
		t.Error("the relay's start on the new stream kept the old stream's done sequences")
	}
	rig.relays.framesMu.Lock()
	left := len(run.relay.identities)
	rig.relays.framesMu.Unlock()
	if left != 0 {
		t.Errorf("the relay's start on the new stream kept %d messages of the old one, want none: they would take places the new stream's messages need at the record's limit", left)
	}
}

// Messages a relay acknowledged with no completion on a stream since made again take no place at
// the record's limit from the new stream's messages, whether the read of the new stream or the
// relay's start on it comes first. Their open receipts stay open.
func TestAReplacedStreamsHistoryTakesNoPlaceAtTheRecordsLimit(t *testing.T) {
	t.Parallel()
	const sessionID, remade = "ses_presence_history", "stream-made-again"
	for _, row := range []struct {
		name       string
		startFirst bool
	}{{"the read, then the start", false}, {"the start, then the read", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPresenceRig(t, bus.StreamPresence{StreamID: presenceStream, FirstSeq: 1})
			rig.relays.acknowledgedKept = 2
			rig.acknowledge(sessionID, presenceStream, 101, 102)
			start := func() {
				rig.relays.relayStarted(rig.runs[sessionID], bus.SessionConsumerStart{StreamID: remade, CreatedAt: presenceStart})
			}
			if row.startFirst {
				start()
			}
			rig.stream.set(bus.StreamPresence{StreamID: remade, FirstSeq: 1})
			rig.cycle(t)
			if !row.startFirst {
				start()
			}
			rig.acknowledge(sessionID, remade, 3, 4)
			held := rig.relays.messageHeld(rig.runs[sessionID], remade, 3)
			if held.identity == nil {
				t.Error("the relay forgot message 3 of the stream it is on, though it holds only 2 of them, the limit")
			}
			requireCounts(t, rig.met, outcomeCounts{historyEvictedMetric: 0, openReceiptsMetric: 4})
		})
	}
}

// A completion that comes after the relay started on the new stream, through a token of a copy sent
// on the old one, is counted, and the next read of the new stream keeps nothing of it.
func TestALateCompletionOnAStreamTheRelayLeftKeepsNothingAfterTheNextRead(t *testing.T) {
	t.Parallel()
	const sessionID, remade = "ses_presence_left", "stream-made-again"
	rig := newPresenceRig(t, bus.StreamPresence{StreamID: presenceStream, FirstSeq: 1})
	rig.owe(sessionID, presenceStream, 7)
	run := rig.runs[sessionID]
	held := rig.relays.messageHeld(run, presenceStream, 7)
	rig.relays.relayStarted(run, bus.SessionConsumerStart{StreamID: remade, CreatedAt: presenceStart})
	kept := func() (identity, done bool) {
		rig.relays.framesMu.Lock()
		defer rig.relays.framesMu.Unlock()
		return run.relay.identities[held.identity.key] != nil, run.relay.done[presenceStream] != nil
	}
	rig.relays.framesMu.Lock()
	rig.relays.wholeDoneLocked(&relayToken{state: relayTokenPublished}, held.record, held.identity)
	rig.relays.framesMu.Unlock()
	requireCounts(t, rig.met, outcomeCounts{doneOutcome: 1})
	if identity, done := kept(); !identity || !done {
		t.Fatalf("the plant did not take: after the late completion the relay holds the message %t and its done sequence %t, want both", identity, done)
	}
	rig.stream.set(bus.StreamPresence{StreamID: remade, FirstSeq: 1})
	rig.cycle(t)
	if identity, done := kept(); identity || done {
		t.Errorf("after a read of the stream the relay is on, it keeps the old stream's message %t and done sequence %t, want neither", identity, done)
	}
}

// A relay's restart that read its stream before the stream was made again, and that the relay
// applies after a read of the new one, leaves the old stream retired: its message is owed in no
// gauge, and the relay's end counts no refusal for its notice.
func TestARestartOnAReplacedStreamLeavesItRetired(t *testing.T) {
	t.Parallel()
	const sessionID, remade = "ses_presence_late_start", "stream-made-again"
	rig := newPresenceRig(t, bus.StreamPresence{StreamID: presenceStream, FirstSeq: 1})
	rig.owe(sessionID, presenceStream, 7)
	run := rig.runs[sessionID]
	rig.stream.set(bus.StreamPresence{StreamID: remade, FirstSeq: 1})
	rig.cycle(t)
	rig.relays.relayStarted(run, bus.SessionConsumerStart{StreamID: presenceStream, CreatedAt: presenceStart})
	unowed := outcomeCounts{awaitingReceiptMetric: 0, owedSeries(recipientUnresponsive): 0}
	if wrong := unowed.mismatches(t, rig.met); wrong != "" {
		t.Errorf("after a late start on the replaced stream: %s", wrong)
	}
	rig.cycle(t)
	rig.relays.relayStarted(run, bus.SessionConsumerStart{StreamID: remade, CreatedAt: presenceStart})
	rig.relays.framesMu.Lock()
	left := len(run.relay.identities)
	rig.relays.framesMu.Unlock()
	if left != 0 {
		t.Errorf("the relay's start on the new stream kept %d messages of the old one, want none", left)
	}
}

// A stream that a restore brings back under its own identity is the relay's again at the next read
// of it: its messages are owed and take their retries, and the relay's end counts them.
func TestAReadOfTheRelaysOwnStreamEndsItsRetirement(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_presence_restored"
	rig := newPresenceRig(t, bus.StreamPresence{StreamID: presenceStream, FirstSeq: 1})
	rig.owe(sessionID, presenceStream, 7)
	rig.stream.set(bus.StreamPresence{StreamID: "stream-between", FirstSeq: 1})
	rig.cycle(t)
	if owed := rig.owedOf(sessionID); len(owed) != 0 {
		t.Fatalf("the plant did not take: after a read of another stream the relay owes %v, want nothing", owed)
	}
	rig.relays.relayStarted(rig.runs[sessionID], bus.SessionConsumerStart{StreamID: presenceStream, CreatedAt: presenceStart})
	rig.stream.set(bus.StreamPresence{StreamID: presenceStream, FirstSeq: 1})
	rig.cycle(t)
	if owed := rig.owedOf(sessionID); !slices.Equal(owed, []uint64{7}) {
		t.Errorf("after a read of the relay's own stream the relay owes %v, want its message 7", owed)
	}
	requireCounts(t, rig.met, outcomeCounts{awaitingReceiptMetric: 1})
}

// Acknowledged messages of a retired stream that its run can still frame take their places at the
// record's limit, so the limit holds while they stay.
func TestARetiredStreamsHistoryCountsAtTheRecordsLimitWhileItStays(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_presence_limit"
	rig := newPresenceRig(t, bus.StreamPresence{StreamID: presenceStream, FirstSeq: 1})
	rig.relays.acknowledgedKept = 2
	rig.acknowledge(sessionID, presenceStream, 101, 102)
	rig.stream.set(bus.StreamPresence{StreamID: "stream-made-again", FirstSeq: 1})
	rig.cycle(t)
	rig.acknowledge(sessionID, presenceStream, 103)
	for seq, want := range map[uint64]bool{101: false, 102: true, 103: true} {
		if held := rig.relays.messageHeld(rig.runs[sessionID], presenceStream, seq); (held.identity != nil) != want {
			t.Errorf("past the limit of 2 the relay holds message %d of the retired stream: %t, want %t", seq, held.identity != nil, want)
		}
	}
	requireCounts(t, rig.met, outcomeCounts{historyEvictedMetric: 1, openReceiptsMetric: 3})
}

func TestAStreamReadThatARelayStartOvertakesRetiresNothingOfTheRelaysStream(t *testing.T) {
	t.Parallel()
	rig := newPresenceRig(t, bus.StreamPresence{StreamID: presenceStream, FirstSeq: 9})
	const sessionID, remade = "ses_presence_overtaken", "stream-made-again"
	rig.owe(sessionID, presenceStream, 11)
	rig.stream.during = func() {
		rig.relays.relayStarted(rig.runs[sessionID], bus.SessionConsumerStart{StreamID: remade, CreatedAt: presenceStart})
		rig.owe(sessionID, remade, 3)
	}
	rig.cycle(t)
	if owed := rig.owedOf(sessionID); !slices.Equal(owed, []uint64{3, 11}) {
		t.Fatalf("after a read of the old stream that the relay's start overtook the relay owes %v, want 3 of the stream it started on and 11, which that read still held", owed)
	}
	rig.stream.mu.Lock()
	rig.stream.during = nil
	rig.stream.mu.Unlock()
	rig.stream.set(bus.StreamPresence{StreamID: remade, FirstSeq: 1})
	rig.cycle(t)
	if owed := rig.owedOf(sessionID); !slices.Equal(owed, []uint64{3}) {
		t.Fatalf("after a read of the stream the relay is on it owes %v, want 3 alone", owed)
	}
	rig.stream.set(bus.StreamPresence{StreamID: "stream-made-a-third-time", FirstSeq: 1})
	rig.cycle(t)
	if owed := rig.owedOf(sessionID); len(owed) != 0 {
		t.Fatalf("after a fresh read of a newer stream the relay owes %v, want nothing, though it has not started there", owed)
	}
	rig.requireRemoved(t, 0)
}

// TestTheHeldFirstSequenceFollowsTheStreamWithNoRegistration runs the listener's presence observer
// on a clocktest.Fake over the listener's own reads of the stream (streamPresenceReads), and
// registers no session at all. The observer's first cycle, one presenceInterval in, over a stream
// that holds three messages, leaves the listener holding the stream's identity and exactly the
// first sequence the stream's own info reports, not another of the sequences it holds. A purge
// then raises the stream's first sequence: the held value stands until the clock moves one more
// presenceInterval, and the cycle at that tick holds the new first sequence, so the listener holds
// it within 60 seconds of the change on the observer's clock with no registration to read it.
// Last, the stream is made again under a fresh identity (recreateStream), and the cycle at the
// next tick holds that identity with the new stream's first sequence.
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
	cycle := func(what string) {
		next := fake.Now().Add(presenceInterval)
		fake.AwaitArmedAt(t, what+" to be armed", next)
		fake.Advance(presenceInterval)
		fake.AwaitArmedAt(t, what+" to end", next.Add(presenceInterval))
	}
	stream := rig.streamID(t)
	for range 3 {
		rig.store(t, subject)
	}
	first := streamFirstSeq(t, rig.harness.client)
	if front := held(); front != (heldStreamFront{}) {
		t.Fatalf("the listener holds %+v before the observer's first cycle, want nothing", front)
	}
	cycle("the presence observer's first cycle")
	before := held()
	if before != (heldStreamFront{streamID: stream, firstSeq: first}) {
		t.Fatalf("after the observer's first cycle the listener holds %+v, want stream %s at the stream's first sequence %d", before, stream, first)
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
	remadeFirst := streamFirstSeq(t, rig.harness.client)
	if remadeFirst == 0 || remadeFirst > restarted {
		t.Fatalf("the remade stream holds first sequence %d, want one from 1 to %d, the sequence the row stored at", remadeFirst, restarted)
	}
	if front := held(); front.streamID != remade || front.firstSeq != remadeFirst {
		t.Errorf("the observer's cycle one presenceInterval after the stream was made again under %s left the listener holding %+v, want that identity at the stream's first sequence %d", remade, front, remadeFirst)
	}
}
