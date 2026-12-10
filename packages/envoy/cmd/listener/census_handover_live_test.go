package main

import (
	"fmt"
	"slices"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/censusstate"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// l-v-census-handover (docs/architecture.md, "Each batch", "A new baseline and a lost record"): the
// census's changes of holder with no kill and no pause, on a cluster of three servers of its own
// with the stream and the census durable at three replicas, and two listener executables of the
// observation build. A move of the census consumer's leader before the holder records its batch,
// and one after, and then the loss of the census record, whose bucket the listeners make again at
// three replicas.
func TestTheCensusCountsOnceAcrossALeaderMoveAndALostRecord(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	env := []string{bus.ReplicasEnvVar + "=3", config.StreamCensusListIntervalEnvVar + "=2s"}
	a := startCensusListener(t, cluster.URL(), "census-handover-a", env...)
	url := cluster.Servers[0].URL()
	wire := newCensusWire(t, url, nil)
	wire.caughtUp(t)
	b := startCensusListener(t, cluster.URL(), "census-handover-b", env...)
	wire.caughtUp(t)
	requireCensusReplicated(t, wire)
	holder, other := censusHolderOf(t, wire, a, b)
	move := func() { cluster.StepDownConsumer(t, testnats.Connect(t, url), bus.Stream, bus.CensusDurable) }

	// H1, a move of the consumer's leader before the holder records its batch.
	holder, other = leaderMoveCase(t, wire, holder, other, move, listenertest.BarrierCensusBeforeCommit)

	// H2, a move of the consumer's leader after the holder records its batch.
	holder, other = leaderMoveCase(t, wire, holder, other, move, listenertest.BarrierCensusAfterCommit)

	// H3, a lost record. First U grows by the stated number, through the tail rule.
	stated := wire.frontierRecord(t).Record.Uncounted + 4
	fetch, _ := holder.heldAt(t, listenertest.BarrierCensusBeforeFetch)
	removed := wire.storedN(t, 4)
	wire.deleted(t, removed...)
	holder.Control.Release(t, fetch.ID)
	holder.listReadNow(t)
	a.awaitUncounted(t, stated)
	b.awaitUncounted(t, stated)
	resets, counted := censusResets(t, a, b), a.counted(t)+b.counted(t)

	fetch, _ = holder.heldAt(t, listenertest.BarrierCensusBeforeFetch)
	holderFrom := holder.counted(t)
	held := wire.storedN(t, 3)
	seq := holder.Control.Seq(t)
	counting := holder.Control.Arm(t, listenertest.BarrierCensusBeforeCommit, listenertest.Selector{})
	holder.Control.Release(t, fetch.ID)
	if report := holder.Control.AwaitReached(t, seq, counting).Census; report == nil || report.FirstSeq != held[0] || report.LastSeq != held[2] {
		t.Fatalf("census-before-commit held %+v, want the batch %v", report, held)
	}
	holder.awaitCounted(t, holderFrom+len(held))
	if err := wire.js.DeleteKeyValue(wire.ctx, bus.CensusBucket); err != nil {
		t.Fatalf("delete the census bucket: %v", err)
	}
	wire.purged(t, jetstream.WithPurgeSequence(held[2]+1))
	testwait.Until(t, fmt.Sprintf("the census durable's acknowledgement floor to pass the purged batch through %d", held[2]), func() (string, bool) {
		info, err := wire.consumers.CensusInfo(wire.ctx)
		return fmt.Sprintf("%+v (%v)", info, err), err == nil && info.AckFloor >= held[2]
	})
	seq = holder.Control.Seq(t)
	holder.Control.Release(t, counting.ID)
	if settled := censusSettledAfter(t, holder, seq); settled.Census.End != listenertest.CensusEndRecordedInNewCount || settled.Census.LastSeq != held[2] {
		t.Fatalf("the held batch settled as %+v, want %s through %d", *settled.Census, listenertest.CensusEndRecordedInNewCount, held[2])
	}
	record := testwait.Until(t, "the new count's record in the census bucket", func() (censusstate.FrontierRead, bool) {
		read, err := wire.admin.ReadFrontier(wire.ctx)
		return read, err == nil && read.Record != nil && read.Record.Frontier >= held[2]
	})
	for _, listener := range []*censusListener{a, b} {
		testwait.Until(t, "the listener "+listener.machineID+" to serve the new count's record", func() (string, bool) {
			served := listener.Control.CensusRecord(t)
			return fmt.Sprintf("%+v", served.Record), served.Record != nil && served.Record.Nonce == record.Record.Nonce
		})
	}
	requireCensusBucketReplicated(t, wire)
	if got := censusResets(t, a, b); got != resets+1 {
		t.Fatalf("the listeners counted %v resets between them after the loss, want one more than the %v before", got, resets)
	}
	if got := censusUncountedOf(t, a, b); got != 0 {
		t.Fatalf("the largest uncounted total the listeners serve once the new count started is %d, want 0", got)
	}
	if got := a.counted(t) + b.counted(t); got != counted+len(held) {
		t.Fatalf("the listeners counted %d team messages between them after the loss, want %d: each held message once", got, counted+len(held))
	}

	// One more message removed unread above the new count's floor, then the set G.
	fetch, _ = holder.heldAt(t, listenertest.BarrierCensusBeforeFetch)
	above := wire.stored(t)
	wire.deleted(t, above)
	holder.Control.Release(t, fetch.ID)
	holder.listReadNow(t)
	g := wire.storedN(t, 5)
	testwait.Until(t, fmt.Sprintf("the listeners to have counted the %d messages of G", len(g)), func() (int, bool) {
		got := a.counted(t) + b.counted(t)
		return got, got == counted+len(held)+len(g)
	})
	last := wire.caughtUp(t)
	requireRecord(t, "after G was counted", wire.frontierRecord(t), last, nil, 1)
	a.awaitUncounted(t, 1)
	b.awaitUncounted(t, 1)
	if got := censusResets(t, a, b); got != resets+1 {
		t.Fatalf("the listeners counted %v resets between them at the last read, want %v", got, resets+1)
	}
	if got := a.counted(t) + b.counted(t); got != counted+len(held)+len(g) {
		t.Fatalf("the listeners counted %d team messages between them at the last read, want %d: the held batch once and G once", got, counted+len(held)+len(g))
	}
}

// leaderMoveCase runs one leader-move case and answers the listener that holds the count after it
// and the other: the holder counts a batch of three messages of a set of six, stored while it
// waits before a fetch, and holds at barrier, census-before-commit (before its record) or
// census-after-commit (after it, before its acknowledgement), while the rest of the set is stored.
// The row reads its count, moves the census consumer's leader, and waits until the other listener
// reports census-after-start and has counted the rest of the set, and, where the holder had not
// recorded its batch, that batch too, which the server delivers to it again after AckWait. Only
// then is the holder released; the row waits for its census-batch-settled report and its next
// pull. Before the record, the set counts once plus the batch once more, and the holder's commit
// is refused; after it, the set counts once. Either way the holder counts nothing more.
func leaderMoveCase(t *testing.T, wire *censusWire, holder, other *censusListener, move func(), barrier string) (*censusListener, *censusListener) {
	t.Helper()
	recorded := barrier == listenertest.BarrierCensusAfterCommit
	holderFrom, otherFrom := holder.counted(t), other.counted(t)
	fetch, _ := holder.heldAt(t, listenertest.BarrierCensusBeforeFetch)
	batch := wire.storedN(t, 3)
	seq := holder.Control.Seq(t)
	hold := holder.Control.Arm(t, barrier, listenertest.Selector{})
	holder.Control.Release(t, fetch.ID)
	if report := holder.Control.AwaitReached(t, seq, hold).Census; report == nil || report.FirstSeq != batch[0] || report.LastSeq != batch[2] {
		t.Fatalf("%s held %+v, want the batch %v", barrier, report, batch)
	}
	set := append(slices.Clone(batch), wire.storedN(t, 3)...)
	holder.awaitCounted(t, holderFrom+len(batch))
	holderBefore := holder.counted(t)

	seq = other.Control.Seq(t)
	move()
	other.Control.Await(t, seq, "the other listener's census-after-start report once the consumer's leader moved", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventPassed && event.Barrier == listenertest.BarrierCensusAfterStart
	})
	again := len(set)
	if recorded {
		again = len(set) - len(batch)
	}
	testwait.Until(t, fmt.Sprintf("the other listener to count at least the %d messages of the set the move left it", again), func() (int, bool) {
		got := other.counted(t) - otherFrom
		return got, got >= again
	})
	last := wire.caughtUp(t)

	seq = holder.Control.Seq(t)
	holder.Control.Release(t, hold.ID)
	settled := censusSettledAfter(t, holder, seq)
	holder.Control.Await(t, settled.Seq, "the released holder to pull again", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventPassed && event.Barrier == listenertest.BarrierCensusBeforeFetch
	})
	want := listenertest.CensusEndAcknowledged
	if !recorded {
		want = listenertest.CensusEndDroppedAtRefusedCommit
	}
	if report := settled.Census; report.End != want || report.LastSeq != batch[2] {
		t.Fatalf("the released holder settled its batch as %+v, want %s through %d", *report, want, batch[2])
	}
	if got := holder.counted(t); got != holderBefore {
		t.Fatalf("the released holder counted %d team messages, want the %d it had counted before the move", got, holderBefore)
	}
	extra := len(batch)
	if recorded {
		extra = 0
	}
	if got := holder.counted(t) - holderFrom + other.counted(t) - otherFrom; got != len(set)+extra {
		t.Fatalf("the listeners counted %d of the set's messages between them, want the set's %d plus %d counted again", got, len(set), extra)
	}
	if read := wire.frontierRecord(t); read.Record.Frontier != last || len(read.Record.Awaited) != 0 {
		t.Fatalf("after the case the census record holds frontier %d and awaits %v, want frontier %d and nothing awaited", read.Record.Frontier, read.Record.Awaited, last)
	}
	return other, holder
}

// censusSettledAfter waits for the listener's next census-batch-settled report after seq, and
// answers it.
func censusSettledAfter(t *testing.T, listener *censusListener, seq uint64) listenertest.Event {
	t.Helper()
	event := listener.Control.Await(t, seq, "the listener "+listener.machineID+" to settle its batch", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventCensusBatchSettled
	})
	if event.Census == nil {
		t.Fatalf("census-batch-settled of %s carries no report: %+v", listener.machineID, event)
	}
	return event
}

// censusHolderOf answers the listener of a and b that holds the count, and the other: it stores
// one message and reads which of them counts it.
func censusHolderOf(t *testing.T, wire *censusWire, a, b *censusListener) (*censusListener, *censusListener) {
	t.Helper()
	fromA, fromB := a.counted(t), b.counted(t)
	wire.stored(t)
	testwait.Until(t, "one of the two listeners to count the stored message", func() (string, bool) {
		x, y := a.counted(t)-fromA, b.counted(t)-fromB
		return fmt.Sprintf("%d and %d", x, y), x+y == 1
	})
	wire.caughtUp(t)
	if a.counted(t) > fromA {
		return a, b
	}
	return b, a
}

// requireCensusReplicated fails unless the stream and the census durable each run on three
// servers: a leader and two replicas.
func requireCensusReplicated(t *testing.T, wire *censusWire) {
	t.Helper()
	stream, err := wire.stream.Info(wire.ctx)
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	durable, err := wire.stream.Consumer(wire.ctx, bus.CensusDurable)
	if err != nil {
		t.Fatalf("read the census durable: %v", err)
	}
	info := durable.CachedInfo()
	if stream.Config.Replicas != 3 || info.Cluster == nil || info.Cluster.Leader == "" || len(info.Cluster.Replicas) != 2 {
		t.Fatalf("the stream has %d replicas and the census durable runs as %+v, want three servers each", stream.Config.Replicas, info.Cluster)
	}
}

// requireCensusBucketReplicated fails unless the census bucket runs on three servers: after its
// loss the first listener store to read it finds it gone and makes it again at the deployment's
// copies (bus.ReplicasEnvVar), and the test's own store, at one copy, reads it only after that.
func requireCensusBucketReplicated(t *testing.T, wire *censusWire) {
	t.Helper()
	stream, err := wire.js.Stream(wire.ctx, "KV_"+bus.CensusBucket)
	if err != nil {
		t.Fatalf("read the census bucket's stream: %v", err)
	}
	info, err := stream.Info(wire.ctx)
	if err != nil {
		t.Fatalf("read the census bucket's stream: %v", err)
	}
	if info.Config.Replicas != 3 || info.Cluster == nil || len(info.Cluster.Replicas) != 2 {
		t.Fatalf("the census bucket made again after its loss has %d replicas and runs as %+v, want three servers", info.Config.Replicas, info.Cluster)
	}
}

// censusResets is envoy_stream_census_resets_total summed across the listeners.
func censusResets(t *testing.T, listeners ...*censusListener) float64 {
	t.Helper()
	var sum float64
	for _, listener := range listeners {
		resets, _ := listener.sample(t, streamCensusResetsMetric)
		sum += resets
	}
	return sum
}

// censusUncountedOf is the largest envoy_stream_messages_uncounted_total the listeners serve.
func censusUncountedOf(t *testing.T, listeners ...*censusListener) uint64 {
	t.Helper()
	var largest float64
	for _, listener := range listeners {
		uncounted, _ := listener.sample(t, censusstate.UncountedSeries)
		largest = max(largest, uncounted)
	}
	return uint64(largest)
}
