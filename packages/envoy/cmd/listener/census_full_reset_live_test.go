package main

import (
	"fmt"
	"math"
	"strings"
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

// l-v-census-full-reset (docs/architecture.md, "A new baseline and a lost record"): both census
// objects, the record's bucket and the census durable, erased while no listener runs, on a NATS
// server of the test's own with two listener executables of the observation build. B1 removes a
// prefix of the stream too, so the new baseline starts at the stream's first sequence past it; B2
// erases again with the first sequence unchanged, so only the baseline's write time, which the
// test brackets with the host's wall clock, shows the new baseline.
func TestLosingBothCensusObjectsStartsANewVisibleBaseline(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	a := startCensusListener(t, uri, "census-reset-a")
	wire := newCensusWire(t, uri, nil)
	wire.caughtUp(t)
	b := startCensusListener(t, uri, "census-reset-b")
	wire.caughtUp(t)
	holder, _ := censusHolderOf(t, wire, a, b)

	// The earlier count: Q, one of its messages removed unread.
	fetch, _ := holder.heldAt(t, listenertest.BarrierCensusBeforeFetch)
	q := wire.storedN(t, 300)
	wire.deleted(t, q[20])
	holder.Control.Release(t, fetch.ID)
	earlierTeam := 1 + (len(q) - 1) // the probe, and Q but its removed message
	testwait.Until(t, fmt.Sprintf("the listeners to have counted the probe and the %d messages of Q the stream holds", len(q)-1), func() (int, bool) {
		got := a.counted(t) + b.counted(t)
		return got, got == earlierTeam
	})
	wire.caughtUp(t)
	earlier := wire.frontierRecord(t)
	a.awaitUncounted(t, 1)
	b.awaitUncounted(t, 1)
	earlierA, earlierB := a.scrape(t), b.scrape(t)
	t.Logf("the earlier count's record: %+v at revision %d", *earlier.Record, earlier.Revision)
	t.Logf("the earlier count's reads:\n%s\n%s", censusSeriesOf(earlierA), censusSeriesOf(earlierB))
	if got := censusResets(t, a, b); got != 0 {
		t.Fatalf("the listeners counted %v resets at the first baseline, before any loss, want none", got)
	}

	// B1: both objects erased, a prefix removed, the removed message of Q among it, so the 258
	// messages of Q the earlier count counted last stay, and S stored with one of its messages
	// removed, all while no listener runs.
	a.stopped(t)
	b.stopped(t)
	wire.erased(t)
	wire.purged(t, jetstream.WithPurgeSequence(q[42]))
	s := wire.storedN(t, 7)
	wire.deleted(t, s[3])
	stream, err := wire.stream.Info(wire.ctx)
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	first := stream.State.FirstSeq
	if first != q[42] {
		t.Fatalf("UNKNOWN: the stream's first sequence is %d after the purge, want %d", first, q[42])
	}
	retained := len(q) - 42

	a = startCensusListener(t, uri, "census-reset-a")
	b = startCensusListener(t, uri, "census-reset-b")
	newTeam := retained + len(s) - 1
	testwait.Until(t, fmt.Sprintf("the new count to have counted the %d retained messages of Q and the %d of S the stream holds", retained, len(s)-1), func() (int, bool) {
		got := a.counted(t) + b.counted(t)
		return got, got >= newTeam
	})
	last := wire.caughtUp(t)
	record := wire.frontierRecord(t)
	t.Logf("the new count's record: %+v at revision %d", *record.Record, record.Revision)
	if record.Record.BaselineSequence != first || record.Record.Frontier != last || len(record.Record.Awaited) != 0 || record.Record.Uncounted != 1 {
		t.Fatalf("the new count's record holds baseline sequence %d, frontier %d, awaited %v and uncounted %d; want the stream's first sequence %d at the restart, frontier %d, nothing awaited and the one hole of S",
			record.Record.BaselineSequence, record.Record.Frontier, record.Record.Awaited, record.Record.Uncounted, first, last)
	}
	for _, listener := range []*censusListener{a, b} {
		listener.awaitServedBaseline(t, *record.Record)
	}
	newA, newB := a.scrape(t), b.scrape(t)
	t.Logf("the new count's reads:\n%s\n%s", censusSeriesOf(newA), censusSeriesOf(newB))
	if got := censusUncountedOf(t, a, b); got != 1 {
		t.Fatalf("the largest uncounted total the listeners serve is %d, want 1: the hole of S, and none of the removed prefix", got)
	}
	if got := a.counted(t) + b.counted(t); got != newTeam || got == earlierTeam {
		t.Fatalf("the new count counted %d team messages, want the %d retained messages of Q and the %d of S once each, which is not the earlier total %d", got, retained, len(s)-1, earlierTeam)
	}
	if got := censusResets(t, a, b); got != 0 {
		t.Fatalf("the listeners counted %v resets after both census objects were erased, want none", got)
	}
	requireNewBaselineLine(t, a, b)

	// B2: both objects erased again, the stream's first sequence unchanged.
	noted, _ := a.sample(t, censusstate.BaselineTimestampSeries)
	a.stopped(t)
	b.stopped(t)
	t1 := time.Now()
	wire.erased(t)
	a = startCensusListener(t, uri, "census-reset-a")
	b = startCensusListener(t, uri, "census-reset-b")
	testwait.Until(t, "both listeners to serve one record of the bucket made again after the erasure", func() (string, bool) {
		x, y := a.Control.CensusRecord(t), b.Control.CensusRecord(t)
		made := func(served listenertest.CensusRecord) bool {
			return served.Record != nil && served.Bucket != nil && served.Bucket.After(t1)
		}
		return fmt.Sprintf("%+v and %+v", x, y), made(x) && made(y) && x.Record.BaselineWrittenAt.Equal(y.Record.BaselineWrittenAt)
	})
	t2 := time.Now()
	again := wire.frontierRecord(t)
	t.Logf("the second new baseline's record: %+v at revision %d, between %s and %s", *again.Record, again.Revision, t1.UTC().Format(time.RFC3339Nano), t2.UTC().Format(time.RFC3339Nano))
	written := again.Record.BaselineWrittenAt
	if again.Record.BaselineSequence != record.Record.BaselineSequence {
		t.Fatalf("the second new baseline's sequence is %d, want the earlier %d: the first sequence did not move", again.Record.BaselineSequence, record.Record.BaselineSequence)
	}
	if written.Before(t1) || written.After(t2) || float64(written.UnixNano())/1e9 <= noted {
		t.Fatalf("the second new baseline was written at %s, want between %s and %s and later than the noted %v", written.Format(time.RFC3339Nano), t1.UTC().Format(time.RFC3339Nano), t2.UTC().Format(time.RFC3339Nano), noted)
	}
	for _, listener := range []*censusListener{a, b} {
		listener.awaitServedBaseline(t, *again.Record)
	}
}

// stopped stops the listener with SIGTERM and waits for its exit.
func (l *censusListener) stopped(t *testing.T) {
	t.Helper()
	l.Signal(t, syscall.SIGTERM)
	testwait.Receive(t, "the listener "+l.machineID+" to exit at its SIGTERM", l.Exited)
}

// erased deletes both census objects: the record's bucket and the census durable.
func (w *censusWire) erased(t *testing.T) {
	t.Helper()
	if err := w.js.DeleteKeyValue(w.ctx, bus.CensusBucket); err != nil {
		t.Fatalf("delete the census bucket: %v", err)
	}
	if err := w.stream.DeleteConsumer(w.ctx, bus.CensusDurable); err != nil {
		t.Fatalf("delete the census durable: %v", err)
	}
}

// awaitServedBaseline waits until the listener serves record's baseline sequence and write time.
func (l *censusListener) awaitServedBaseline(t *testing.T, record censusstate.Frontier) {
	t.Helper()
	at := float64(record.BaselineWrittenAt.UnixNano()) / 1e9
	testwait.Until(t, fmt.Sprintf("the listener %s to serve the baseline sequence %d written at %v", l.machineID, record.BaselineSequence, at), func() (string, bool) {
		sequence, served := l.sample(t, censusstate.BaselineSequenceSeries)
		written, servedAt := l.sample(t, censusstate.BaselineTimestampSeries)
		return fmt.Sprintf("%v at %v (served: %t, %t)", sequence, written, served, servedAt),
			served && servedAt && sequence == float64(record.BaselineSequence) && math.Abs(written-at) < 1e-6
	})
}

// requireNewBaselineLine fails unless the listeners logged one new baseline between them, naming
// unknown earlier coverage, and no line of either names a first deployment or a recovered
// history.
func requireNewBaselineLine(t *testing.T, listeners ...*censusListener) {
	t.Helper()
	var lines []string
	for _, listener := range listeners {
		if logged := listener.Output.Lines(`"msg":"census new baseline"`); logged != "" {
			lines = append(lines, strings.Split(strings.TrimSpace(logged), "\n")...)
		}
		for _, claim := range []string{"first deployment", "first_deployment", "recovered history", "recovered_history"} {
			if claimed := listener.Output.Lines(claim); claimed != "" {
				t.Fatalf("the listener %s logged a claim of %q:\n%s", listener.machineID, claim, claimed)
			}
		}
	}
	if len(lines) != 1 || !strings.Contains(lines[0], `"earlier_coverage":"unknown"`) {
		t.Fatalf("the listeners logged %d new baselines between them, want one naming unknown earlier coverage:\n%s", len(lines), strings.Join(lines, "\n"))
	}
}

// censusSeriesOf is the census's lines of a listener's /metrics body: its stored, uncounted,
// reset and baseline samples.
func censusSeriesOf(body string) string {
	var lines []string
	for line := range strings.Lines(body) {
		if strings.HasPrefix(line, streamMessagesStoredMetric) || strings.HasPrefix(line, censusstate.UncountedSeries) ||
			strings.HasPrefix(line, streamCensusResetsMetric) || strings.HasPrefix(line, "envoy_stream_census_baseline_") {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	return strings.Join(lines, "\n")
}
