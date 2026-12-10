package main

import (
	"fmt"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/censusstate"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The census frontier's process cases (docs/architecture.md, "Each batch", "The start rule", "The
// tail rule"): each row runs listener executables of the observation build on an account of its
// own, holds them at the census's barriers through their control servers, kills them there, and
// reads the counts from their /metrics and the record from NATS.

// censusHolesPinnedTTL is the PinnedTTL of the census build C4 runs: the row holds the counting
// listener before a fetch while it stores and deletes some 600 messages, and the listener keeps
// its pin only while it pulls, so the hold must end well within the TTL. frontierTTL, 3 s, leaves
// a loaded machine too little of it.
const censusHolesPinnedTTL = 15 * time.Second

// censusHolesSubject is the subject C4 stores the messages it then deletes on: one other than
// frontierSubject, so the census meets the holes on a subject it has never counted.
const censusHolesSubject = "notifications.team.census-holes"

// censusListenerBinaryPinnedFor is the listener's observation build whose census durable has
// pinnedTTL as its PinnedTTL, as censusListenerBinary is for frontierTTL.
func censusListenerBinaryPinnedFor(t *testing.T, pinnedTTL time.Duration) string {
	t.Helper()
	return listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}, X: []string{"main.censusPinnedTTLBuild=" + pinnedTTL.String()}})
}

// startCensusProcess starts a listener process as options say, with its observation control
// server and the shared /v1 bearer, and waits until it is ready. The census binary is the default.
func startCensusProcess(t *testing.T, options listenertest.Options) *censusListener {
	t.Helper()
	if options.Binary == "" {
		options.Binary = censusListenerBinary(t)
	}
	options.Token, options.Observe = listenerTestToken, true
	started := listenertest.Start(t, options)
	listener := &censusListener{Listener: started, machineID: options.MachineID}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("listener %s:\n%s", options.MachineID, started.Output.String())
		}
	})
	started.WaitForOutput(t, readyLine)
	return listener
}

// startHeldCensusListener starts a listener process of the census build as machineID against the
// NATS at uri with census-before-fetch held from its start (ENVOY_OBSERVATION_HOLD), and waits
// until its census waits there, before its first fetch. It answers the listener and that hold.
func startHeldCensusListener(t *testing.T, uri, machineID string) (*censusListener, listenertest.Hold) {
	t.Helper()
	listener := startCensusProcess(t, listenertest.Options{NATSURL: uri, MachineID: machineID, Holds: []string{listenertest.BarrierCensusBeforeFetch}})
	reached := listener.Control.Await(t, 0, "the census of "+machineID+" to wait before its first fetch", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventReached && event.Barrier == listenertest.BarrierCensusBeforeFetch
	})
	for _, hold := range listener.Control.Holds(t) {
		if hold.ID == reached.Hold {
			return listener, hold
		}
	}
	t.Fatalf("the hold %s that caught the census of %s before its first fetch is not among its holds", reached.Hold, machineID)
	return nil, listenertest.Hold{}
}

// killed kills the listener with SIGKILL and waits for its exit.
func (l *censusListener) killed(t *testing.T) {
	t.Helper()
	l.Signal(t, syscall.SIGKILL)
	testwait.Receive(t, "the killed listener "+l.machineID+" to exit", l.Exited)
}

// heldAt arms a process-wide hold of barrier on the listener and waits until its census waits
// there, and answers the hold and what the census reported at the barrier.
func (l *censusListener) heldAt(t *testing.T, barrier string) (listenertest.Hold, *listenertest.CensusReport) {
	t.Helper()
	seq := l.Control.Seq(t)
	hold := l.Control.Arm(t, barrier, listenertest.Selector{})
	return hold, l.Control.AwaitReached(t, seq, hold).Census
}

// listReadNow moves the listener's controlled clock a default list interval (5 minutes), which
// brings its census's next read of the consumer list due, and waits until the census has read the
// list and passed census-before-fetch after it, so what runs at that read is done.
func (l *censusListener) listReadNow(t *testing.T) {
	t.Helper()
	reads, _ := l.sample(t, streamCensusListReadsMetric)
	l.Control.Advance(t, 5*time.Minute)
	testwait.Until(t, "the census of "+l.machineID+" to read the consumer list once its clock moved", func() (float64, bool) {
		got, _ := l.sample(t, streamCensusListReadsMetric)
		return got, got > reads
	})
	after := l.Control.Seq(t)
	l.Control.Await(t, after, "the census of "+l.machineID+" to pass census-before-fetch after its read of the consumer list", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventPassed && event.Barrier == listenertest.BarrierCensusBeforeFetch
	})
}

// awaitUncounted waits until the listener serves want as envoy_stream_messages_uncounted_total.
func (l *censusListener) awaitUncounted(t *testing.T, want uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the listener %s to serve an uncounted total of %d", l.machineID, want), func() (string, bool) {
		got, served := l.sample(t, censusstate.UncountedSeries)
		return fmt.Sprintf("%v (served: %t)", got, served), served && got == float64(want)
	})
}

// awaitsAll reports whether the record read awaits every sequence of sequences.
func awaitsAll(read censusstate.FrontierRead, sequences []uint64) bool {
	return !slices.ContainsFunc(sequences, func(sequence uint64) bool { return !slices.Contains(read.Record.Awaited, sequence) })
}

// killedStart is what killedHolders leaves: the row's view of the stream, the first listener's
// machine id, the set H it stored, the batch X of H the first listener counted, that listener's
// count of team messages at its kill, and the record the second listener's start commit wrote.
type killedStart struct {
	wire    *censusWire
	first   string
	set     []uint64
	batch   []uint64
	counted int
	record  censusstate.FrontierRead
}

// killedHolders runs a listener pair of its own, name-a and name-b, against the NATS at uri: A
// holds the count and counts a batch X of three messages, stored while it waited before a fetch
// so that they come in one batch, and holds it at census-before-commit; rest more messages are
// stored, which complete the set H; A is killed there. B then gains the pin and makes its start
// commit, which awaits X, at F the durable's delivered sequence, and is killed at
// census-after-start, before it counts anything.
func killedHolders(t *testing.T, uri, name string, rest int) killedStart {
	t.Helper()
	a := startCensusListener(t, uri, name+"-a")
	wire := newCensusWire(t, uri, nil)
	wire.caughtUp(t)
	b := startCensusListener(t, uri, name+"-b")
	wire.caughtUp(t)
	if got := b.counted(t); got != 0 {
		t.Fatalf("UNKNOWN: the second listener counted %d team messages while the first held the count", got)
	}

	fetch, _ := a.heldAt(t, listenertest.BarrierCensusBeforeFetch)
	batch := wire.storedN(t, 3)
	seq := a.Control.Seq(t)
	counting := a.Control.Arm(t, listenertest.BarrierCensusBeforeCommit, listenertest.Selector{})
	a.Control.Release(t, fetch.ID)
	if held := a.Control.AwaitReached(t, seq, counting).Census; held == nil || held.FirstSeq != batch[0] || held.LastSeq != batch[2] {
		t.Fatalf("census-before-commit held %+v, want the batch %v", held, batch)
	}
	a.awaitCounted(t, len(batch))
	before := wire.frontierRecord(t)

	seq = b.Control.Seq(t)
	started := b.Control.Arm(t, listenertest.BarrierCensusAfterStart, listenertest.Selector{})
	set := append(slices.Clone(batch), wire.storedN(t, rest)...)
	counted := a.counted(t)
	a.killed(t)
	b.Control.AwaitReached(t, seq, started)
	record := wire.frontierRecord(t)
	delivered := wire.info(t).Delivered
	if record.Revision != before.Revision+1 || record.Record.Frontier != delivered || !awaitsAll(record, batch) || record.Record.Uncounted != before.Record.Uncounted {
		t.Fatalf("the second listener's start commit wrote %+v at revision %d; want one commit past %d, at the durable's delivered sequence %d, awaiting the batch %v, with the uncounted total %d",
			*record.Record, record.Revision, before.Revision, delivered, batch, before.Record.Uncounted)
	}
	if got := b.counted(t); got != 0 {
		t.Fatalf("the second listener counted %d team messages before its first count", got)
	}
	b.killed(t)
	return killedStart{wire: wire, first: name + "-a", set: set, batch: batch, counted: counted, record: record}
}

// removed removes every message of the set the killed start awaited: one from inside the stream
// (DeleteMsg), and then the others with a purge through the set's last.
func (k killedStart) removed(t *testing.T) {
	t.Helper()
	k.wire.deleted(t, k.set[1])
	k.wire.purged(t, jetstream.WithPurgeSequence(k.set[len(k.set)-1]+1))
}

// C4. A holder killed while it holds, counted and not committed, a batch of two messages with
// more than 256 holes between them leaves its successor a start that awaits the two alone and adds
// each hole once to U, in that start commit; the two count once more, and the successor's later
// read of the consumer list adds nothing. The row holds the counting listener before a fetch while
// it stores m1, 300 messages on another subject and m2, and deletes the 300.
func TestAKilledHolderCountsEachHoleBetweenItsPendingMessagesOnce(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	binary := censusListenerBinaryPinnedFor(t, censusHolesPinnedTTL)
	a := startCensusProcess(t, listenertest.Options{Binary: binary, NATSURL: uri, MachineID: "census-holes-a"})
	wire := newCensusWire(t, uri, nil)
	wire.caughtUp(t)
	b := startCensusProcess(t, listenertest.Options{Binary: binary, NATSURL: uri, MachineID: "census-holes-b"})
	wire.caughtUp(t)
	if got := b.counted(t); got != 0 {
		t.Fatalf("UNKNOWN: the second listener counted %d team messages while the first held the count", got)
	}

	fetch, _ := a.heldAt(t, listenertest.BarrierCensusBeforeFetch)
	m1 := wire.stored(t)
	for range bus.CensusMaxAckPending + 44 {
		wire.storedOn(t, censusHolesSubject)
	}
	m2 := wire.stored(t)
	var holes []uint64
	for sequence := m1 + 1; sequence < m2; sequence++ {
		holes = append(holes, sequence)
	}
	wire.deleted(t, holes...)
	seq := a.Control.Seq(t)
	counting := a.Control.Arm(t, listenertest.BarrierCensusBeforeCommit, listenertest.Selector{})
	a.Control.Release(t, fetch.ID)
	if held := a.Control.AwaitReached(t, seq, counting).Census; held == nil || held.FirstSeq != m1 || held.LastSeq != m2 {
		t.Fatalf("census-before-commit held %+v, want the batch of m1 %d and m2 %d", held, m1, m2)
	}
	a.awaitCounted(t, 2)
	before := wire.frontierRecord(t)
	if before.Record.Frontier != m1-1 {
		t.Fatalf("UNKNOWN: the record is at frontier %d before the batch of m1 %d, want the sequence before it", before.Record.Frontier, m1)
	}

	seq = b.Control.Seq(t)
	started := b.Control.Arm(t, listenertest.BarrierCensusAfterStart, listenertest.Selector{})
	a.killed(t)
	b.Control.AwaitReached(t, seq, started)
	want := before.Record.Uncounted + uint64(len(holes))
	read := wire.frontierRecord(t)
	requireRecord(t, "after the successor's start commit", read, m2, []uint64{m1, m2}, want)
	if read.Revision != before.Revision+1 {
		t.Fatalf("the successor's start commit is at revision %d, want its first commit, one past %d", read.Revision, before.Revision)
	}
	b.Control.Release(t, started.ID)

	b.awaitCounted(t, 2)
	requireRecord(t, "after the successor counted m1 and m2", wire.frontierRecord(t), m2, nil, want)
	b.listReadNow(t)
	requireRecord(t, "after the successor's later read of the consumer list", wire.frontierRecord(t), m2, nil, want)
	b.awaitUncounted(t, want)
}

// C5. A message the stream removed at its end, with no later message, counts once in U at the
// holder's next read of the consumer list, with no change of holder: the tail rule. The row holds
// the holder before its next fetch while it stores the message and deletes it, brings the next
// read of the consumer list due on the holder's controlled clock, and waits for that read and one
// fetch after the release.
func TestARemovalAtTheTailIsCountedWithNoLaterMessage(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	a := startCensusListener(t, uri, "census-tail-a")
	wire := newCensusWire(t, uri, nil)
	wire.caughtUp(t)
	b := startCensusListener(t, uri, "census-tail-b")
	wire.caughtUp(t)
	wire.stored(t)
	a.awaitCounted(t, 1)
	last := wire.caughtUp(t)
	before := wire.frontierRecord(t)
	requireRecord(t, "with the first message counted", before, last, nil, before.Record.Uncounted)
	pinned := wire.info(t).PinnedClientID

	fetch, _ := a.heldAt(t, listenertest.BarrierCensusBeforeFetch)
	removed := wire.stored(t)
	wire.deleted(t, removed)
	a.Control.Advance(t, 5*time.Minute)
	reads, _ := a.sample(t, streamCensusListReadsMetric)
	a.Control.Release(t, fetch.ID)
	testwait.Until(t, "the holder's first read of the consumer list after the release", func() (float64, bool) {
		got, _ := a.sample(t, streamCensusListReadsMetric)
		return got, got > reads
	})
	after := a.Control.Seq(t)
	a.Control.Await(t, after, "the holder to fetch after its read of the consumer list", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventPassed && event.Barrier == listenertest.BarrierCensusBeforeFetch
	})

	want := before.Record.Uncounted + 1
	requireRecord(t, "after the holder's read of the consumer list", wire.frontierRecord(t), removed, nil, want)
	a.awaitUncounted(t, want)
	if info, err := wire.stream.Info(wire.ctx); err != nil || info.State.LastSeq != removed {
		t.Fatalf("the stream's state is %+v (%v), want its last sequence the removed %d: no later message", info, err, removed)
	}
	if info := wire.info(t); info.PinnedClientID != pinned {
		t.Fatalf("the durable pins %q after the tail rule, want the holder's %q still", info.PinnedClientID, pinned)
	}
	if got, other := a.counted(t), b.counted(t); got != 1 || other != 0 {
		t.Fatalf("the listeners counted %d and %d team messages, want the holder's 1 and none", got, other)
	}
}

// C6. A holder killed after its start commit, before its first count, leaves its awaited list to
// the next: A counts a batch X of a set H and is killed holding it before its commit, B's start
// commit awaits X and B is killed after it, and A, started again, keeps X on the list though its
// range (F, d] holds none of it, and counts each message of H once, X once more than the killed A.
func TestAKillAfterTheStartCommitKeepsTheAwaitedList(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	k := killedHolders(t, uri, "census-kill-after-start", 2)

	again, fetch := startHeldCensusListener(t, uri, k.first)
	seq := again.Control.Seq(t)
	started := again.Control.Arm(t, listenertest.BarrierCensusAfterStart, listenertest.Selector{})
	again.Control.Release(t, fetch.ID)
	again.Control.AwaitReached(t, seq, started)
	if read := k.wire.frontierRecord(t); read.Record.Frontier < k.record.Record.Frontier || !awaitsAll(read, k.batch) {
		t.Fatalf("the restarted listener's start commit wrote %+v; want the frontier at or past %d and the batch %v still awaited", *read.Record, k.record.Record.Frontier, k.batch)
	}
	again.Control.Release(t, started.ID)

	again.awaitCounted(t, len(k.set))
	last := k.wire.caughtUp(t)
	requireRecord(t, "after the restarted listener counted H", k.wire.frontierRecord(t), last, nil, k.record.Record.Uncounted)
	if got := again.counted(t); got+k.counted != len(k.set)+len(k.batch) {
		t.Fatalf("the killed and the restarted listener counted %d and %d team messages, want H's %d once and the batch's %d once more", k.counted, got, len(k.set), len(k.batch))
	}
}

// S21 as processes. The record of a holder killed after its start commit awaits three messages; a
// DeleteMsg and a purge remove them, and a full batch of 256 is stored before the next listener's
// first fetch. Its start reconciles first: its one commit takes the three off the list, adds each
// once to U and joins the batch, at the record's bound; a later read of the consumer list adds none
// again.
func TestAStartReconcilesRemovedAwaitedMessagesBeforeJoiningAFullBatchAsProcesses(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	k := killedHolders(t, uri, "census-full-batch", 0)
	k.removed(t)

	again, fetch := startHeldCensusListener(t, uri, k.first)
	full := k.wire.storedN(t, bus.CensusMaxAckPending)
	seq := again.Control.Seq(t)
	started := again.Control.Arm(t, listenertest.BarrierCensusAfterStart, listenertest.Selector{})
	again.Control.Release(t, fetch.ID)
	reached := again.Control.AwaitReached(t, seq, started)
	want := k.record.Record.Uncounted + uint64(len(k.set))
	requireFullRecovery(t, k, reached, want)
	again.Control.Release(t, started.ID)

	requireCountedAfterRecovery(t, k, again, len(full), want)
}

// S22 as processes. In the same setup, the next listener's stream get that would prove whether an
// awaited message remains is held unanswered: the start proves nothing, so the record stays as it
// was and bounded, and the batch is neither observed nor acknowledged. Once the held get is
// released and reads are answered again, one recovery commit reconciles and joins the batch, and
// the later counts are exact.
func TestAStartWithAnUnansweredAwaitedReadKeepsItsBoundedRecordAsProcesses(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	k := killedHolders(t, uri, "census-held-read", 0)
	k.removed(t)

	relay := testnats.StartUnansweredRelayOn(t, uri, "$JS.API.STREAM.MSG.GET."+bus.Stream)
	again, fetch := startHeldCensusListener(t, relay.URL(), k.first)
	full := k.wire.storedN(t, bus.CensusMaxAckPending)
	release := make(chan struct{})
	relay.HoldNext(release)
	seq := again.Control.Seq(t)
	again.Control.Release(t, fetch.ID)
	left := again.Control.Await(t, seq, "the batch of the start whose stream get is held to settle", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventCensusBatchSettled
	})
	if left.Census == nil || left.Census.End != listenertest.CensusEndLeft {
		t.Fatalf("the batch of the start whose stream get is held settled as %+v, want %s", left.Census, listenertest.CensusEndLeft)
	}
	if sent := relay.Sent(); sent < 1 {
		t.Fatalf("UNKNOWN: the listener sent %d stream gets, so none was held", sent)
	}
	read := k.wire.frontierRecord(t)
	if read.Revision != k.record.Revision || read.Record.Frontier != k.record.Record.Frontier || !slices.Equal(read.Record.Awaited, k.record.Record.Awaited) ||
		read.Record.Uncounted != k.record.Record.Uncounted || len(read.Record.Awaited) > censusstate.MaxAwaited {
		t.Fatalf("after the start that proved nothing the record is %+v at revision %d, want %+v at revision %d, bounded", *read.Record, read.Revision, *k.record.Record, k.record.Revision)
	}
	if got := again.counted(t); got != 0 {
		t.Fatalf("the listener counted %d team messages at a start that proved nothing, want none", got)
	}
	if info := k.wire.info(t); info.NumAckPending != bus.CensusMaxAckPending {
		t.Fatalf("after the start that proved nothing the durable holds %d unacknowledged, want the batch's %d", info.NumAckPending, bus.CensusMaxAckPending)
	}

	seq = again.Control.Seq(t)
	started := again.Control.Arm(t, listenertest.BarrierCensusAfterStart, listenertest.Selector{})
	close(release)
	reached := again.Control.AwaitReached(t, seq, started)
	want := k.record.Record.Uncounted + uint64(len(k.set))
	requireFullRecovery(t, k, reached, want)
	again.Control.Release(t, started.ID)

	requireCountedAfterRecovery(t, k, again, len(full), want)
}

// requireFullRecovery fails unless the record, read when the next listener's start reached
// census-after-start, is that start's one recovery commit: one past the killed start's record,
// none of the removed set awaited, U grown to want, and the full batch awaited at the record's
// bound, with F at the batch's highest sequence.
func requireFullRecovery(t *testing.T, k killedStart, reached listenertest.Event, want uint64) {
	t.Helper()
	read := k.wire.frontierRecord(t)
	record := read.Record
	if read.Revision != k.record.Revision+1 || record.Uncounted != want || len(record.Awaited) != censusstate.MaxAwaited ||
		reached.Census == nil || record.Frontier != reached.Census.LastSeq || slices.ContainsFunc(k.set, func(sequence uint64) bool { return slices.Contains(record.Awaited, sequence) }) {
		t.Fatalf("the recovery start wrote frontier %d, %d awaited (first %v) and uncounted %d at revision %d, reaching census-after-start with %+v; want one commit past %d, the batch's 256 awaited through its last, none of %v, and uncounted %d",
			record.Frontier, len(record.Awaited), record.Awaited[:min(len(record.Awaited), 3)], record.Uncounted, read.Revision, reached.Census, k.record.Revision, k.set, want)
	}
}

// requireCountedAfterRecovery waits until the next listener has counted the full batch of n, and
// fails unless the record then holds nothing awaited and the uncounted total want, and holds it
// still after the listener's later read of the consumer list, which it serves.
func requireCountedAfterRecovery(t *testing.T, k killedStart, again *censusListener, n int, want uint64) {
	t.Helper()
	again.awaitCounted(t, n)
	last := k.wire.caughtUp(t)
	requireRecord(t, "after the full batch was counted", k.wire.frontierRecord(t), last, nil, want)
	again.listReadNow(t)
	requireRecord(t, "after a later read of the consumer list", k.wire.frontierRecord(t), k.wire.caughtUp(t), nil, want)
	again.awaitUncounted(t, want)
}
