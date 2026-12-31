package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
	natsgo "github.com/nats-io/nats.go"
)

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

func (f *fakePresence) ReadSequencePresence(_ context.Context, _ string, _ bus.SequenceBinding, targets []bus.SequenceTarget) []bus.SequenceResult {
	f.mu.Lock()
	defer f.mu.Unlock()
	results := make([]bus.SequenceResult, len(targets))
	for i, target := range targets {
		result := &results[i]
		result.Sequence = target.Sequence
		f.reads = append(f.reads, target.Sequence)
		if err := f.fail[target.Sequence]; err != nil {
			result.Err = err
			for j := i + 1; j < len(results); j++ {
				results[j] = bus.SequenceResult{Sequence: targets[j].Sequence, Err: err}
			}
			break
		}
		result.Presence = bus.SequencePresent
		if f.missing[target.Sequence] {
			result.Presence = bus.SequenceAbsent
		}
	}
	return results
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
			const warned = "presence observer could not resolve an owed message; unresolved messages wait for the next cycle"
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
	rig.stream.set(bus.StreamPresence{StreamID: "stream-made-again", FirstSeq: 1, NumDeleted: 1})
	rig.cycle(t)
	rig.requireReads(t, "the cycle over the new stream")
	rig.requireRemoved(t, 0)
	if owed := rig.owedOf(sessionID); len(owed) != 0 {
		t.Fatalf("after the new stream the relay owes %v, want nothing", owed)
	}
	requireCounts(t, rig.met, outcomeCounts{awaitingReceiptMetric: 0, owedSeries(recipientUnresponsive): 0})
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

type exactPresenceRig struct {
	*presenceRig
	js    natsgo.JetStreamContext
	fault *bustest.UnreadableReads
	info  *bustest.StreamInfoReplies
	id    string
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
	fault := bustest.StartUnreadableReads(t, info.URL())
	client := bustest.Client(t, fault.URL(), bustest.Answered(t)...)
	consumers, err := bus.ConnectSessionConsumers([]string{fault.URL()}, 0, nil, bustest.Answered(t)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(consumers.Close)
	reads := streamPresenceReads{consumers: consumers, client: client}
	rig := newPresenceRigWithReads(t, bus.StreamPresence{}, reads)
	return &exactPresenceRig{presenceRig: rig, js: js, fault: fault, info: info, id: cfg.Metadata[bus.StreamIDMetadataKey]}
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
	const warning = "presence observer could not resolve an owed message; unresolved messages wait for the next cycle"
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
				if lines := linesIn(rig.logs.String(), "presence observer could not resolve an owed message; unresolved messages wait for the next cycle", map[string]any{"stream_seq": float64(4)}); len(lines) != 1 {
					t.Errorf("unresolved sequence has %d warnings, want one:\n%s", len(lines), rig.logs.String())
				}
				if lines := linesIn(rig.logs.String(), "presence observer could not resolve an owed message; unresolved messages wait for the next cycle", map[string]any{"stream_seq": float64(4)}); len(lines) == 1 {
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
