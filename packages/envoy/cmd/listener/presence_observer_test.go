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
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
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

func (f *fakePresence) ReadSequencePresence(_ context.Context, _ bus.SequenceBinding, targets []bus.SequenceTarget) []bus.SequenceResult {
	results := make([]bus.SequenceResult, len(targets))
	var notFound []int
	for i, target := range targets {
		f.mu.Lock()
		f.reads = append(f.reads, target.Sequence)
		hold, held := f.holds[target.Sequence]
		f.mu.Unlock()
		if held {
			close(hold.reached)
			<-hold.release
		}
		f.mu.Lock()
		err, missing := f.fail[target.Sequence], f.missing[target.Sequence]
		f.mu.Unlock()
		if err != nil {
			for j := i; j < len(results); j++ {
				results[j] = bus.SequenceResult{Sequence: targets[j].Sequence, Err: err}
			}
			for _, j := range notFound {
				results[j].Err = err
			}
			return results
		}
		results[i] = bus.SequenceResult{Sequence: target.Sequence, Presence: bus.SequencePresent, Answered: true}
		if missing {
			results[i].Presence = bus.SequenceUnknown
			notFound = append(notFound, i)
		}
	}
	for _, i := range notFound {
		results[i].Presence = bus.SequenceAbsent
	}
	return results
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
	return newPresenceRigWithReads(t, state, nil)
}

func newPresenceRigWithReads(t *testing.T, state bus.StreamPresence, reads presenceReads) *presenceRig {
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
	if reads == nil {
		reads = rig.stream
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := startPresenceObserver(ctx, relays, reads, rig.fake, presenceInterval, logging.NewWithWriter("test", rig.logs))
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

func (r *presenceRig) complete(record *relayRecord, identities ...*relayIdentity) {
	r.relays.framesMu.Lock()
	defer r.relays.framesMu.Unlock()
	for _, identity := range identities {
		r.relays.replyCountedLocked(&relayToken{}, record, identity, bus.RelayReplyDone, true, false, false, "")
	}
}

func (r *presenceRig) identities(sessionID, streamID string, seqs ...uint64) (*relayRecord, []*relayIdentity) {
	r.relays.framesMu.Lock()
	defer r.relays.framesMu.Unlock()
	record := r.runs[sessionID].relay
	var held []*relayIdentity
	for _, seq := range seqs {
		held = append(held, record.identities[relayIdentityKey{streamID: streamID, seq: seq}])
	}
	return record, held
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
		t.Errorf("%s: the observer read %v, want %v", what, got, want)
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

// Under interest retention num_deleted can change before every cycle, and each change makes every
// owed message due for a read again. The cycles still reach a removed message behind more present
// ones than a cycle reads, and one removed just after its read: each goes on where the one before it
// stopped, reads no more than presenceReadLimit and begins the next sweep with no sequence read
// twice. The first sequence stays below both removed messages all along. Control:
// cycles that start at the oldest owed message read the same ones each time and never count the
// removal behind them.
func TestARemovalBehindTheReadBudgetCountsWhileEachCycleFindsANewHole(t *testing.T) {
	t.Parallel()
	const owedMessages = 2*presenceReadLimit + 88
	rig := newPresenceRig(t, bus.StreamPresence{StreamID: presenceStream, FirstSeq: 1, NumDeleted: 1})
	const sessionID = "ses_presence_behind_budget"
	owed := seqsFrom(1, owedMessages)
	rig.owe(sessionID, presenceStream, owed...)
	const passed = 5
	rig.stream.remove(owedMessages, true)
	for i, want := range []struct {
		reads   []uint64
		removed float64
	}{
		{owed[:presenceReadLimit], 0},
		{owed[presenceReadLimit : 2*presenceReadLimit], 0},
		{slices.Concat(owed[2*presenceReadLimit:], owed[:presenceReadLimit-88]), 2},
	} {
		rig.stream.set(bus.StreamPresence{StreamID: presenceStream, FirstSeq: 1, NumDeleted: uint64(i + 1)})
		rig.cycle(t)
		rig.requireReads(t, fmt.Sprintf("cycle %d", i+1), want.reads...)
		rig.requireRemoved(t, want.removed)
		requireCounts(t, rig.met, outcomeCounts{presenceBacklogMetric: owedMessages - presenceReadLimit})
		rig.stream.remove(passed, true)
	}
	if left := rig.owedOf(sessionID); !slices.Equal(left, slices.Concat(owed[:passed-1], owed[passed:owedMessages-1])) {
		t.Fatalf("after the removals the relay owes %d messages, want the %d present ones", len(left), owedMessages-2)
	}
}

// New messages keep coming while a removed one waits behind the reads: before each cycle the
// session completes what the last cycle read and is owed as many new messages, so the owed ones stay
// more than a cycle reads. The sweep under way ends at the highest sequence owed when it began, so
// it comes back to the removed message (5) in the third cycle. Control: a sweep with no end goes on
// to the new messages each time and never comes back.
func TestNewMessagesDoNotKeepTheReadsFromARemovalBehindThem(t *testing.T) {
	t.Parallel()
	const removed, block = 5, uint64(presenceReadLimit)
	rig := newPresenceRig(t, bus.StreamPresence{StreamID: presenceStream, FirstSeq: 1, NumDeleted: 1})
	const sessionID = "ses_presence_moving_end"
	rig.owe(sessionID, presenceStream, seqsFrom(1, 600)...)
	owedTo := uint64(600)
	for i, want := range []struct {
		reads   []uint64
		removed float64
	}{
		{seqsFrom(1, presenceReadLimit), 0},
		{seqsFrom(1+block, presenceReadLimit), 0},
		{slices.Concat(seqsFrom(1+2*block, 88), []uint64{removed}, seqsFrom(601, presenceReadLimit-89)), 1},
	} {
		rig.stream.set(bus.StreamPresence{StreamID: presenceStream, FirstSeq: 1, NumDeleted: uint64(i + 1)})
		rig.cycle(t)
		rig.requireReads(t, fmt.Sprintf("cycle %d", i+1), want.reads...)
		rig.requireRemoved(t, want.removed)
		rig.stream.remove(removed, true)
		record, read := rig.identities(sessionID, presenceStream, slices.DeleteFunc(want.reads, func(seq uint64) bool { return seq == removed })...)
		rig.complete(record, read...)
		rig.owe(sessionID, presenceStream, seqsFrom(owedTo+1, presenceReadLimit)...)
		owedTo += block
	}
}

// Three cycles break off at a read that gets no answer, and a new message arrives after each: the
// sweep under way still ends where it was to end when it began, since its end moves with the reads
// that were made and not with those that a cycle had only selected. So the removed low message (2)
// has its turn once the sweep's own messages are read. Control: an end that moves with the
// selection takes in each new message, and the reads never come back to it.
func TestCyclesThatBreakOffDoNotMoveTheEndOfTheirSweep(t *testing.T) {
	t.Parallel()
	rig := newPresenceRig(t, bus.StreamPresence{StreamID: presenceStream, FirstSeq: 1, NumDeleted: 1})
	const sessionID = "ses_presence_breaks_off"
	rig.owe(sessionID, presenceStream, 2, 3, 4)
	for i, want := range []struct {
		fails   uint64
		reads   []uint64
		removed float64
	}{
		{3, []uint64{2, 3}, 0},
		{4, []uint64{4}, 0},
		{5, []uint64{2, 3}, 0},
		{6, []uint64{2}, 1},
	} {
		rig.stream.set(bus.StreamPresence{StreamID: presenceStream, FirstSeq: 1, NumDeleted: uint64(i + 1)})
		rig.stream.failRead(want.fails, natsgo.ErrTimeout)
		rig.cycle(t)
		rig.requireReads(t, fmt.Sprintf("cycle %d", i+1), want.reads...)
		rig.requireRemoved(t, want.removed)
		rig.stream.remove(2, true)
		rig.owe(sessionID, presenceStream, uint64(5+i))
	}
}

// Another message fails beside the removed ones (3, 4 and 5) at each visit of the sweep. A cycle that
// broke off is followed by one that reads its answered, unproved messages alone. Where that one
// breaks off too, the message that failed (4) leaves it and waits for its next turn, and the others
// stay in it, read (3) or not yet (5). Then the sweep goes on where it had stopped, at 7. Control: a
// sweep that just goes on reads each removed message only beside a fresh failure, and counts none.
func TestAFreshFailureInEachCycleKeepsNoRemovalFromItsProof(t *testing.T) {
	t.Parallel()
	rig := newPresenceRig(t, bus.StreamPresence{StreamID: presenceStream, FirstSeq: 1, NumDeleted: 3})
	const sessionID = "ses_presence_fresh_failure"
	rig.owe(sessionID, presenceStream, 3, 4, 5, 6, 7)
	for _, seq := range []uint64{3, 4, 5} {
		rig.stream.remove(seq, true)
	}
	for i, want := range []struct {
		fails   uint64
		reads   []uint64
		removed float64
	}{
		{6, []uint64{3, 4, 5, 6}, 0},
		{4, []uint64{3, 4}, 0},
		{8, []uint64{3, 5}, 2},
		{8, []uint64{7, 4, 8}, 2},
		{8, []uint64{4}, 3},
	} {
		rig.stream.failRead(want.fails, natsgo.ErrTimeout)
		rig.cycle(t)
		rig.requireReads(t, fmt.Sprintf("cycle %d", i+1), want.reads...)
		rig.requireRemoved(t, want.removed)
		rig.stream.failRead(want.fails, nil)
		if i == 0 {
			record, failed := rig.identities(sessionID, presenceStream, 6)
			rig.complete(record, failed...)
			rig.owe(sessionID, presenceStream, 8)
		}
	}
}

// A cycle with nothing to read ends a repeat that waits: its messages go into the next batch with
// the others. Control: a repeat that outlives such a cycle reads its message (3) alone, and the
// removed one beside it (5) counts a cycle later.
func TestACycleWithNothingToReadEndsARepeat(t *testing.T) {
	t.Parallel()
	const first = "ses_presence_repeat_first"
	for _, row := range []struct {
		name    string
		settled []uint64
		holes   uint64
	}{
		{"no message is owed", []uint64{3, 4}, 1},
		{"the stream has no hole", []uint64{4}, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPresenceRig(t, bus.StreamPresence{StreamID: presenceStream, FirstSeq: 1, NumDeleted: 1})
			rig.owe(first, presenceStream, 3, 4)
			rig.stream.remove(3, true)
			rig.stream.failRead(4, natsgo.ErrTimeout)
			rig.cycle(t)
			rig.requireReads(t, "the cycle that breaks off", 3, 4)
			record, settled := rig.identities(first, presenceStream, row.settled...)
			rig.complete(record, settled...)
			rig.stream.set(bus.StreamPresence{StreamID: presenceStream, FirstSeq: 1, NumDeleted: row.holes})
			rig.cycle(t)
			rig.requireReads(t, "the cycle with nothing to read")
			rig.stream.set(bus.StreamPresence{StreamID: presenceStream, FirstSeq: 1, NumDeleted: 1})
			rig.stream.remove(3, false)
			rig.stream.remove(5, true)
			rig.owe("ses_presence_repeat_later", presenceStream, 3, 5)
			rig.cycle(t)
			rig.requireReads(t, "the cycle after it", 3, 5)
			rig.requireRemoved(t, 1)
		})
	}
}

// Over the bus's own reads of a real stream, a batch whose last read gets no answer asks for no
// final proof, so nothing it found missing counts. Two owed messages (4 and 6) whose reads are never
// answered stand among two removed ones (5 and 7), and a new hole before each cycle makes every
// owed message due again: each removal still counts, since the cycle after one that broke off reads
// what that one found missing, and nothing else. Control: a sweep that just goes on counts neither.
func TestReadsThatAreNeverAnsweredKeepNoOtherRemovalFromItsProof(t *testing.T) {
	t.Parallel()
	rig := newExactPresenceRig(t)
	for seq := uint64(10); seq <= 12; seq++ {
		if ack, err := rig.js.Publish("notifications.agent.ses_presence_exact", []byte("stored")); err != nil || ack.Sequence != seq {
			t.Fatalf("store sequence %d: %+v, %v", seq, ack, err)
		}
	}
	const session = "ses_presence_silent"
	rig.owe(session, rig.id, 4, 5, 6, 7)
	for _, seq := range []uint64{5, 7} {
		if err := rig.js.DeleteMsg(bus.Stream, seq); err != nil {
			t.Fatalf("delete %d: %v", seq, err)
		}
	}
	rig.fault.Before(func(read bustest.StoredRead) {
		if read.Seq == 4 || read.Seq == 6 {
			rig.unserved.Misdirect(0, 1, "test.presence.unserved")
		}
	})
	seen := 0
	for i, want := range []struct {
		hole    uint64
		reads   []uint64
		removed float64
	}{{3, []uint64{4}, 0}, {8, []uint64{5, 6}, 0}, {9, []uint64{5}, 1}, {10, []uint64{7, 4}, 1}, {11, []uint64{7}, 2}} {
		if err := rig.js.DeleteMsg(bus.Stream, want.hole); err != nil {
			t.Fatalf("delete %d: %v", want.hole, err)
		}
		rig.cycle(t)
		var reads []uint64
		for _, read := range rig.fault.Reads()[seen:] {
			reads = append(reads, read.Seq)
		}
		seen += len(reads)
		if !slices.Equal(reads, want.reads) {
			t.Errorf("cycle %d read %v, want %v", i+1, reads, want.reads)
		}
		rig.requireRemoved(t, want.removed)
	}
	if owed := rig.owedOf(session); !slices.Equal(owed, []uint64{4, 6}) {
		t.Fatalf("the relay owes %v, want the two whose reads got no answer", owed)
	}
}

// The place where a cycle starts belongs to its stream: the first cycle over a stream made again
// starts at that stream's oldest owed message, wherever the old stream's cycles had come to. The old
// stream's sweep stops at 256 of 600, and the new stream owes more after 256 than one cycle reads.
// Control: a cycle that goes on from 256 leaves the removed message (2) unread and counts nothing.
func TestTheReadsOfANewStreamStartAtItsOldestOwedMessage(t *testing.T) {
	t.Parallel()
	const again = "stream-made-again"
	rig := newPresenceRig(t, bus.StreamPresence{StreamID: presenceStream, FirstSeq: 1, NumDeleted: 1})
	rig.owe("ses_presence_old_stream", presenceStream, seqsFrom(1, 600)...)
	rig.cycle(t)
	rig.requireReads(t, "the cycle over the old stream", seqsFrom(1, presenceReadLimit)...)
	owed := append([]uint64{2}, seqsFrom(presenceReadLimit+1, 344)...)
	rig.owe("ses_presence_new_stream", again, owed...)
	rig.stream.remove(2, true)
	rig.stream.set(bus.StreamPresence{StreamID: again, FirstSeq: 1, NumDeleted: 1})
	rig.cycle(t)
	rig.requireReads(t, "the first cycle over the new stream", owed[:presenceReadLimit]...)
	rig.requireRemoved(t, 1)
}

// A real stream under interest retention, whose retention durable still wants every message, loses
// two owed messages from its inside to a DeleteMsg: one the relay acknowledged (3) and one it did
// not (4). The next cycle counts the second alone, while the stream's first sequence is still below
// both and the owed message after them (9) stays, and reads neither the acknowledged one nor, in
// the cycle after it, anything again. Control: a cycle that reads no single message under interest
// retention counts nothing here.
func TestAnInteriorRemovalUnderInterestRetentionCountsAtTheNextCycle(t *testing.T) {
	t.Parallel()
	rig := newExactPresenceRig(t)
	retention := bus.RetentionDurableConfig()
	if _, err := rig.js.AddConsumer(bus.Stream, &retention); err != nil {
		t.Fatalf("create the retention durable: %v", err)
	}
	info, err := rig.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	interest := info.Config
	interest.Retention = natsgo.InterestPolicy
	if _, err := rig.js.UpdateStream(&interest); err != nil {
		t.Fatalf("switch the stream to interest retention: %v", err)
	}
	const session = "ses_presence_interest"
	rig.acknowledge(session, rig.id, 3)
	rig.owe(session, rig.id, 4, 9)
	for _, seq := range []uint64{3, 4} {
		if err := rig.js.DeleteMsg(bus.Stream, seq); err != nil {
			t.Fatalf("delete %d: %v", seq, err)
		}
	}
	for _, cycle := range []string{"the cycle after the removal", "the cycle after that"} {
		rig.cycle(t)
		rig.requireRemoved(t, 1)
		if owed := rig.owedOf(session); !slices.Equal(owed, []uint64{3, 9}) {
			t.Errorf("%s left owed %v, want the acknowledged 3 and the present 9", cycle, owed)
		}
		if reads := rig.fault.Reads(); len(reads) != 2 || reads[0].Seq != 4 || reads[1].Seq != 9 {
			t.Errorf("after %s the exact reads are %+v, want 4 and 9 once each", cycle, reads)
		}
	}
	requireCounts(t, rig.met, outcomeCounts{presenceBacklogMetric: 0})
	state, err := rig.js.StreamInfo(bus.Stream)
	if err != nil || state.Config.Retention != natsgo.InterestPolicy || state.State.FirstSeq != 1 || state.State.LastSeq != 9 {
		t.Fatalf("control: the stream is %+v, %v; want interest retention over 1 to 9", state, err)
	}
}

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

// The exact reads of a cycle prove no removal, and the one observation after them does. A done to a
// removed message counts the message once on either side of it: one completion where it reaches the
// relay before the proof, and one stream_removed where the removal was proved first. Controls: a
// removal counted at its not-found read expires the first row's message while the proof is out, and
// a done counted whatever ended the message completes the second row's.
func TestADoneBesideARemovalCountsTheMessageOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		proofPending  bool
		removed, done float64
	}{
		{"the done reaches the relay between the read and the proof", true, 0, 1},
		{"the done reaches the relay after the proven removal", false, 1, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPresenceRig(t, bus.StreamPresence{StreamID: presenceStream, FirstSeq: 7, NumDeleted: 1})
			const sessionID = "ses_presence_done_beside"
			rig.owe(sessionID, presenceStream, 7, 8)
			rig.stream.remove(7, true)
			record, removed := rig.identities(sessionID, presenceStream, 7)
			if row.proofPending {
				held := rig.stream.hold(8)
				rig.fake.Set(rig.next)
				rig.next = rig.next.Add(presenceInterval)
				testwait.Receive(t, "the observer's read of the later owed message", held.reached)
				rig.complete(record, removed...)
				close(held.release)
				rig.fake.AwaitArmedAt(t, "the presence observer's cycle after the held read", rig.next)
			} else {
				rig.cycle(t)
				rig.requireRemoved(t, 1)
				rig.complete(record, removed...)
			}
			rig.requireReads(t, "the cycle", 7, 8)
			rig.cycle(t)
			rig.requireRemoved(t, row.removed)
			requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): row.done})
		})
	}
}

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
			const warned = "presence observer could not resolve an owed message; unresolved messages wait for a later cycle"
			if lines := linesIn(rig.logs.String(), warned, map[string]any{"stream_seq": float64(7), "error": failure.err.Error()}); len(lines) != 1 {
				t.Fatalf("the failed read wrote %d lines naming it, want one WARN:\n%s", len(lines), rig.logs.String())
			}
			rig.stream.failRead(7, nil)
			rig.cycle(t)
			rig.requireReads(t, "the cycle after the failure", 8, 7)
			rig.requireRemoved(t, 1)
			requireCounts(t, rig.met, outcomeCounts{presenceBacklogMetric: 0})
		})
	}
}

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

// A read of the stream removes what lies below its first sequence only where the relay last pulled it
// before the read began: 5 goes at once, while 6, which the relay pulls again during the read, and 7,
// which it pulls then for the first time, wait for the next read. Control: a read that removes each of
// them at once, or never.
func TestAMessagePulledDuringAStreamReadWaitsForTheNextRead(t *testing.T) {
	t.Parallel()
	rig := newPresenceRig(t, bus.StreamPresence{StreamID: presenceStream, FirstSeq: 9})
	const sessionID = "ses_presence_pulled"
	rig.owe(sessionID, presenceStream, 5, 6)
	rig.stream.during = func() { rig.owe(sessionID, presenceStream, 6, 7) }
	rig.cycle(t)
	if owed := rig.owedOf(sessionID); !slices.Equal(owed, []uint64{6, 7}) {
		t.Errorf("after a read during which the relay pulled 6 and 7 it owes %v, want both", owed)
	}
	rig.requireRemoved(t, 1)
	rig.stream.mu.Lock()
	rig.stream.during = nil
	rig.stream.mu.Unlock()
	rig.cycle(t)
	if owed := rig.owedOf(sessionID); len(owed) != 0 {
		t.Errorf("after the next read the relay owes %v, want nothing", owed)
	}
	rig.requireRemoved(t, 3)
}

// A pause probe sends a held message again without pulling it, so a probe during a read of the stream
// does not put off the message's removal. Control: a probe that counts as a pull.
func TestAProbeDuringAStreamReadPutsOffNoRemoval(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_presence_probed"
	rig, fake := newRelayRigUnownedOnFakeClock(t)
	met := countOutcomes(rig)
	rig.relays.setOwned(true)
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	item, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	requireFrames(t, standIn.receive(t, 1), item)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	backoff := expireReceiptWaitIntoPause(t, fake, relayPauseFirst)
	since := rig.relays.presenceReadStarts()
	fake.Set(backoff)
	requireFrames(t, standIn.receive(t, 1), item)
	rig.relays.presenceSweep(rig.streamID(t), seq+1, since)
	requireCounts(t, met, outcomeCounts{expirySeries(expiryStreamRemoved): 1})
}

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

type exactPresenceRig struct {
	*presenceRig
	js    natsgo.JetStreamContext
	fault *bustest.UnreadableReads
	info  *bustest.StreamInfoReplies
	id    string

	unserved *testnats.UnansweredRelay
}

func newExactPresenceRig(t *testing.T) *exactPresenceRig {
	t.Helper()
	uri := testnats.URL(t)
	cfg := bustest.ProvisionStream(t, []string{uri}, testnatsstream.Settings{Replicas: 1})
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	for seq := uint64(1); seq <= 9; seq++ {
		if ack, err := js.Publish("notifications.agent.ses_presence_exact", []byte("stored")); err != nil || ack.Sequence != seq {
			t.Fatalf("store sequence %d: %+v, %v", seq, ack, err)
		}
	}
	if err := js.DeleteMsg(bus.Stream, 2); err != nil {
		t.Fatal(err)
	}
	info := bustest.StartStreamInfoReplies(t, uri)
	unserved := testnats.StartUnansweredRelayOn(t, info.URL(), "$JS.API.STREAM.MSG.GET."+bus.Stream)
	fault := bustest.StartUnreadableReads(t, unserved.URL())
	client := bustest.Client(t, fault.URL(), bustest.Answered(t)...)
	consumers, err := bus.ConnectSessionConsumers([]string{fault.URL()}, 0, nil, bustest.Answered(t)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(consumers.Close)
	reads := streamPresenceReads{consumers: consumers, client: client}
	rig := newPresenceRigWithReads(t, bus.StreamPresence{}, reads)
	return &exactPresenceRig{presenceRig: rig, js: js, fault: fault, info: info, id: cfg.Metadata[bus.StreamIDMetadataKey], unserved: unserved}
}

func TestPresenceUnreadableTargetWithUnrelatedHoleStaysOwed(t *testing.T) {
	t.Parallel()
	rig := newExactPresenceRig(t)
	const session = "ses_presence_exact"
	rig.owe(session, rig.id, 4)
	rig.fault.Fail(bustest.SequenceRead, "", -1)
	rig.cycle(t)
	if owed := rig.owedOf(session); !slices.Equal(owed, []uint64{4}) {
		t.Errorf("unreadable target left owed %v, want [4]", owed)
	}
	rig.requireRemoved(t, 0)
	requireCounts(t, rig.met, outcomeCounts{presenceBacklogMetric: 1, awaitingReceiptMetric: 1})
	const warning = "presence observer could not resolve an owed message; unresolved messages wait for a later cycle"
	if lines := linesIn(rig.logs.String(), warning, map[string]any{"stream_seq": float64(4)}); len(lines) != 1 {
		t.Errorf("unreadable target produced %d warnings naming sequence 4, want one:\n%s", len(lines), rig.logs.String())
	}
	if lines := linesIn(rig.logs.String(), warning, map[string]any{"stream_seq": float64(4)}); len(lines) == 1 {
		if cause, ok := lines[0]["error"].(string); !ok || cause == "" {
			t.Error("unresolved warning omitted the cause")
		}
	}
	if got := rig.info.Detailed(); got != 1 {
		t.Errorf("unreadable cycle used %d detailed snapshots, want one", got)
	}
	firstReads := len(rig.fault.Reads())
	rig.fault.Heal()
	rig.cycle(t)
	if got := len(rig.fault.Reads()) - firstReads; got != 1 {
		t.Errorf("healed cycle made %d exact reads, want one retry", got)
	}
	if owed := rig.owedOf(session); !slices.Equal(owed, []uint64{4}) {
		t.Errorf("healed readable target left owed %v, want [4]", owed)
	}
	rig.requireRemoved(t, 0)
	requireCounts(t, rig.met, outcomeCounts{presenceBacklogMetric: 0, awaitingReceiptMetric: 1})
	if got := rig.info.Detailed(); got != 1 {
		t.Errorf("healed positive GET requested another detailed snapshot: total=%d", got)
	}
	rig.cycle(t)
	if got := len(rig.fault.Reads()) - firstReads; got != 1 {
		t.Errorf("successful positive cache made %d reads after healing, want one", got)
	}
}

func TestPresenceFinalMetadataControlsSettlement(t *testing.T) {
	t.Parallel()
	for _, row := range bustest.ExactAbsenceCases() {
		if row.CIOnly {
			continue
		}
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			rig := newExactPresenceRig(t)
			const session = "ses_presence_exact"
			rig.owe(session, rig.id, 4)
			rig.fault.Fail(bustest.SequenceRead, "", -1)
			rig.info.Hooks(nil, func(detailed bool, data []byte) ([]byte, error) {
				if !detailed {
					return data, nil
				}
				return row.Rewrite(data)
			})
			rig.cycle(t)
			wantOwed, wantRemoved, wantBacklog := []uint64{4}, float64(0), float64(1)
			if row.Absent {
				wantOwed, wantRemoved, wantBacklog = nil, 1, 0
			}
			if owed := rig.owedOf(session); !slices.Equal(owed, wantOwed) {
				t.Errorf("final metadata left owed %v, want %v", owed, wantOwed)
			}
			rig.requireRemoved(t, wantRemoved)
			requireCounts(t, rig.met, outcomeCounts{presenceBacklogMetric: wantBacklog})
			if got := rig.info.Detailed(); got != 1 {
				t.Errorf("cycle used %d detailed snapshots, want one", got)
			}
			if !row.Absent {
				if lines := linesIn(rig.logs.String(), "presence observer could not resolve an owed message; unresolved messages wait for a later cycle", map[string]any{"stream_seq": float64(4)}); len(lines) != 1 {
					t.Errorf("unresolved sequence has %d warnings, want one:\n%s", len(lines), rig.logs.String())
				}
				if lines := linesIn(rig.logs.String(), "presence observer could not resolve an owed message; unresolved messages wait for a later cycle", map[string]any{"stream_seq": float64(4)}); len(lines) == 1 {
					if cause, ok := lines[0]["error"].(string); !ok || cause == "" {
						t.Error("unresolved warning omitted the cause")
					}
				}
				rig.fault.Heal()
				before := len(rig.fault.Reads())
				rig.cycle(t)
				if got := len(rig.fault.Reads()) - before; got != 1 {
					t.Errorf("unresolved target made %d healed retries, want one", got)
				}
			}
		})
	}
}

func TestPresenceMultipleCandidatesUseOneFinalSnapshot(t *testing.T) {
	t.Parallel()
	rig := newExactPresenceRig(t)
	for _, seq := range []uint64{4, 5} {
		if err := rig.js.DeleteMsg(bus.Stream, seq); err != nil {
			t.Fatal(err)
		}
	}
	rig.owe("ses_presence_first", rig.id, 4, 5, 6)
	rig.owe("ses_presence_second", rig.id, 4)
	rig.cycle(t)
	rig.requireRemoved(t, 3)
	if got := rig.info.Detailed(); got != 1 {
		t.Errorf("multiple candidates used %d detailed snapshots, want one", got)
	}
	if reads := rig.fault.Reads(); len(reads) != 3 || reads[0].Seq != 4 || reads[1].Seq != 5 || reads[2].Seq != 6 {
		t.Errorf("shared-sequence exact reads = %+v, want 4,5,6 once each", reads)
	}
	if owed := rig.owedOf("ses_presence_first"); !slices.Equal(owed, []uint64{6}) {
		t.Errorf("first session owes %v, want [6]", owed)
	}
	if owed := rig.owedOf("ses_presence_second"); len(owed) != 0 {
		t.Errorf("second session owes %v, want none", owed)
	}
	requireCounts(t, rig.met, outcomeCounts{presenceBacklogMetric: 0})
}

func TestPresenceFinalSnapshotFollowsEverySelectedGET(t *testing.T) {
	t.Parallel()
	for _, restored := range []bool{false, true} {
		name := "delete_after_selected_gets"
		if restored {
			name = "restored_unreadable_after_older_deletion"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newExactPresenceRig(t)
			const session = "ses_presence_ordered"
			rig.owe(session, rig.id, 4, 5)
			rig.fault.Fail(bustest.SequenceRead, "", -1)
			var mu sync.Mutex
			var events []string
			rig.fault.Before(func(read bustest.StoredRead) {
				if read.Kind == bustest.SequenceRead {
					mu.Lock()
					events = append(events, fmt.Sprintf("get:%d", read.Seq))
					mu.Unlock()
				}
			})
			rig.info.Hooks(func(detailed bool) error {
				if !detailed {
					return nil
				}
				mu.Lock()
				events = append(events, "snapshot")
				mu.Unlock()
				if !restored {
					if err := rig.js.DeleteMsg(bus.Stream, 4); err != nil {
						return err
					}
					return rig.js.DeleteMsg(bus.Stream, 5)
				}
				return nil
			}, func(detailed bool, data []byte) ([]byte, error) {
				if !detailed || !restored {
					return data, nil
				}
				mu.Lock()
				late := slices.Contains(events, "get:5")
				mu.Unlock()
				if late {
					return data, nil
				}
				return (bustest.ExactAbsenceCase{Change: func(r map[string]any) {
					s := r["state"].(map[string]any)
					s["messages"], s["num_deleted"], s["deleted"] = 6, 3, []uint64{2, 4, 5}
				}}).Rewrite(data)
			})
			rig.cycle(t)
			mu.Lock()
			got := slices.Clone(events)
			mu.Unlock()
			if !slices.Equal(got, []string{"get:4", "get:5", "snapshot"}) {
				t.Errorf("proof ordering = %v, want both selected GETs before the final snapshot", got)
			}
			if restored {
				if owed := rig.owedOf(session); !slices.Equal(owed, []uint64{4, 5}) {
					t.Errorf("restored unreadable targets left owed %v, want [4 5]", owed)
				}
				rig.requireRemoved(t, 0)
				requireCounts(t, rig.met, outcomeCounts{presenceBacklogMetric: 2})
			} else {
				if owed := rig.owedOf(session); len(owed) != 0 {
					t.Errorf("final snapshot retained genuinely deleted targets %v", owed)
				}
				rig.requireRemoved(t, 2)
			}
		})
	}
}

func TestPresenceReadableAndPrefixControlsUseNoDetailedSnapshot(t *testing.T) {
	t.Parallel()
	for _, removal := range []string{"readable", "prefix", "empty"} {
		t.Run(removal, func(t *testing.T) {
			t.Parallel()
			rig := newExactPresenceRig(t)
			const session = "ses_presence_control"
			rig.owe(session, rig.id, 4)
			var err error
			switch removal {
			case "prefix":
				err = rig.js.PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: 5})
			case "empty":
				err = rig.js.PurgeStream(bus.Stream)
			}
			if err != nil {
				t.Fatal(err)
			}
			rig.cycle(t)
			if removal == "readable" {
				rig.requireRemoved(t, 0)
				if owed := rig.owedOf(session); !slices.Equal(owed, []uint64{4}) {
					t.Errorf("readable target left owed %v, want [4]", owed)
				}
			} else {
				rig.requireRemoved(t, 1)
				if owed := rig.owedOf(session); len(owed) != 0 {
					t.Errorf("prefix sweep left owed %v, want none", owed)
				}
			}
			if got := rig.info.Detailed(); got != 0 {
				t.Errorf("%s control used %d detailed snapshots, want zero", removal, got)
			}
			before := len(rig.fault.Reads())
			rig.cycle(t)
			if got := len(rig.fault.Reads()) - before; got != 0 {
				t.Errorf("unchanged %s control made %d extra reads, want zero", removal, got)
			}
		})
	}
}

func TestPresenceAmbiguousBatchKeepsReadBudgetAndBacklog(t *testing.T) {
	t.Parallel()
	rig := newExactPresenceRig(t)
	for seq := uint64(10); seq <= 303; seq++ {
		if ack, err := rig.js.Publish("notifications.agent.ses_presence_budget", []byte("stored")); err != nil || ack.Sequence != seq {
			t.Fatalf("store sequence %d: %+v, %v", seq, ack, err)
		}
	}
	const session = "ses_presence_budget"
	rig.owe(session, rig.id, seqsFrom(4, 300)...)
	rig.fault.Fail(bustest.SequenceRead, "", -1)
	rig.cycle(t)
	reads := rig.fault.Reads()
	if len(reads) != 256 {
		t.Errorf("ambiguous pass made %d exact reads, want 256", len(reads))
	}
	if got := rig.info.Detailed(); got != 1 {
		t.Errorf("ambiguous batch used %d detailed snapshots, want one", got)
	}
	if owed := rig.owedOf(session); len(owed) != 300 {
		t.Errorf("ambiguous pass retained %d owed identities, want 300", len(owed))
	}
	rig.requireRemoved(t, 0)
	requireCounts(t, rig.met, outcomeCounts{presenceBacklogMetric: 300, awaitingReceiptMetric: 300})
	rig.fault.Heal()
	before := len(reads)
	rig.cycle(t)
	if got := len(rig.fault.Reads()) - before; got != 256 {
		t.Errorf("healed pass made %d exact reads, want 256", got)
	}
	requireCounts(t, rig.met, outcomeCounts{presenceBacklogMetric: 44})
	before = len(rig.fault.Reads())
	rig.cycle(t)
	if got := len(rig.fault.Reads()) - before; got != 44 {
		t.Errorf("next pass made %d exact reads, want remaining 44", got)
	}
	requireCounts(t, rig.met, outcomeCounts{presenceBacklogMetric: 0})
	if got := rig.info.Detailed(); got != 1 {
		t.Errorf("positive retries requested another detailed snapshot: total=%d", got)
	}
}

func TestPresencePositiveResultSurvivesFinalSnapshotFailure(t *testing.T) {
	t.Parallel()
	rig := newExactPresenceRig(t)
	const session = "ses_presence_mixed"
	if err := rig.js.DeleteMsg(bus.Stream, 4); err != nil {
		t.Fatal(err)
	}
	rig.owe(session, rig.id, 3, 4, 5)
	rig.info.Hooks(nil, func(detailed bool, data []byte) ([]byte, error) {
		if detailed {
			return []byte(`{`), nil
		}
		return data, nil
	})
	rig.cycle(t)
	if owed := rig.owedOf(session); !slices.Equal(owed, []uint64{3, 4, 5}) {
		t.Errorf("failed snapshot settled an owed sequence: %v", owed)
	}
	rig.requireRemoved(t, 0)
	requireCounts(t, rig.met, outcomeCounts{presenceBacklogMetric: 1})
	before := len(rig.fault.Reads())
	rig.info.Hooks(nil, nil)
	rig.cycle(t)
	if got := rig.fault.Reads()[before:]; len(got) != 1 || got[0].Seq != 4 {
		t.Errorf("next cycle re-read cached positives %+v, want only unresolved sequence 4", got)
	}
	if owed := rig.owedOf(session); !slices.Equal(owed, []uint64{3, 5}) {
		t.Errorf("retry after restored snapshot left owed %v, want [3 5]", owed)
	}
	rig.requireRemoved(t, 1)
	requireCounts(t, rig.met, outcomeCounts{presenceBacklogMetric: 0})
}
