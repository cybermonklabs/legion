package main

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestASweepRecordLargerThanTheServersMaxPayloadStillRecordsEveryHeldCopy holds 400 copies on four
// lanes, more than a 16 KiB max_payload holds named one by one. The record must still be written,
// within the server's max_payload, and name or cover each copy.
func TestASweepRecordLargerThanTheServersMaxPayloadStillRecordsEveryHeldCopy(t *testing.T) {
	t.Parallel()
	const maxPayload = 16 << 10
	_, url := testnats.StartConfig(t, fmt.Sprintf("max_payload: %d\n", maxPayload), []string{"-js"}, true)
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, url))
	cfg := harness.config
	cfg.keptScanMax = 1000
	cfg.keptPassReadsMax = 1000
	held := map[string][]uint64{}
	for i := range 4 {
		role := fmt.Sprintf("sweep-record-size-%d", i)
		for range 100 {
			held[bus.KeptRoleSubject(role)] = append(held[bus.KeptRoleSubject(role)], keepUnended(t, harness.client, role))
		}
	}
	sweep := newKeptRoleSweep()
	sweepAgain(t, cfg, sweep)
	ctx := testwait.Context(t)
	start, found, err := harness.client.ReadKeptSweepStart(ctx)
	if err != nil || !found {
		t.Fatalf("after the pass the stream holds no sweep record (found %v, %v), want one within max_payload %d", found, err, maxPayload)
	}
	data, err := json.Marshal(start)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) > maxPayload {
		t.Fatalf("the record is %d bytes, past max_payload %d", len(data), maxPayload)
	}
	for subject, seqs := range held {
		var lane *bus.KeptSweepLane
		for i := range start.Held {
			if start.Held[i].Subject == subject {
				lane = &start.Held[i]
			}
		}
		if lane == nil {
			t.Fatalf("the record holds no lane %s, want its %d copies", subject, len(seqs))
		}
		named := map[uint64]bool{}
		for _, copy := range lane.Copies {
			named[copy.Seq] = true
		}
		for _, seq := range seqs {
			if !named[seq] && (lane.Open == 0 || seq < lane.Open || seq > lane.OpenThrough) {
				t.Fatalf("the record's lane %s neither names the copy at %d nor holds it in its open stretch %d-%d", subject, seq, lane.Open, lane.OpenThrough)
			}
		}
	}
}

// TestTheRecordIsWrittenWhenItsHeldStateChangesOrFiveMinutesPass runs passes over a lane whose held
// copy does not change, with the sweep's clock held. The first completed pass must write the
// record, a second pass at the same time must not, a pass after a copy kept on another lane must,
// and a pass five minutes later with nothing changed must write it again, so a listener that
// starts walks at most about five minutes of kept messages again. The control is a pass whose
// context ended before it began: it completes nothing and writes no record.
func TestTheRecordIsWrittenWhenItsHeldStateChangesOrFiveMinutesPass(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	cfg := harness.config
	ctx := testwait.Context(t)
	keepUnended(t, harness.client, "sweep-record-cadence")
	recorded := func() uint64 {
		t.Helper()
		seq, err := harness.client.LastStoredSequence(ctx, bus.KeptSweepSubject)
		if err != nil {
			t.Fatal(err)
		}
		return seq
	}
	at := time.Now()
	sweep := newKeptRoleSweep()
	sweep.now = func() time.Time { return at }
	ended, cancel := context.WithCancel(ctx)
	cancel()
	sweepPassEnded(ended, cfg, sweep)
	if got := recorded(); got != 0 {
		t.Fatalf("control: a pass whose context had ended wrote the record at %d, want none", got)
	}
	sweepAgain(t, cfg, sweep)
	first := recorded()
	if first == 0 {
		t.Fatal("the first completed pass wrote no record")
	}
	sweepAgain(t, cfg, sweep)
	if again := recorded(); again != first {
		t.Fatalf("a second pass at the same time, whose held state did not change, wrote the record at %d after %d, want no write", again, first)
	}
	keepUnended(t, harness.client, "sweep-record-cadence-other")
	sweepAgain(t, cfg, sweep)
	changed := recorded()
	if changed <= first {
		t.Fatalf("the pass after a copy kept on another lane left the record at %d, want a new write past %d", changed, first)
	}
	at = at.Add(5 * time.Minute)
	sweepAgain(t, cfg, sweep)
	if again := recorded(); again <= changed {
		t.Errorf("a pass five minutes after the last write, whose held state did not change, left the record at %d, want a new write past %d", again, changed)
	}
}

// TestAWalkThatFailsPartWayKeepsWhatItRead loses a walk's read past its first copy with its
// connection, in a pass of a sweep that completed a pass of its own and in the first pass of a
// sweep that adopted the record another pass wrote: the next pass must read on from that copy, not
// from where the failed walk began.
func TestAWalkThatFailsPartWayKeepsWhatItRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		adopted bool
	}{
		{name: "after a pass of its own"},
		{name: "after an adopted record", adopted: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness, sweep, first, second := walkLostAfterACompletedPass(t, "sweep-pass-walk-progress", row.adopted)
			if sweep.mark.Sequence != first {
				t.Errorf("after the walk that read the copy at %d and lost its next read, the sweep has read through %d, want %d: the next pass reads on from there", first, sweep.mark.Sequence, first)
			}
			walked := counterValue(t, metricsBody(t, harness), sweepWalkedSeries)
			sweepAgain(t, harness.config, sweep)
			if got := counterValue(t, metricsBody(t, harness), sweepWalkedSeries) - walked; got != 2 {
				t.Errorf("the pass after the failed walk read %d copies, want 2: the copy at %d again, which the failed walk's progress holds, and the copy at %d", got, first, second)
			}
		})
	}
}

func walkLostAfterACompletedPass(t *testing.T, role string, adopted bool) (listenerDeliveryHarness, *keptRoleSweep, uint64, uint64) {
	t.Helper()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, proxy.URL()))
	keepEnded(t, harness.client, role+"-ended", 0)
	sweep := newKeptRoleSweep()
	sweepAgain(t, harness.config, sweep)
	if adopted {
		sweep = newKeptRoleSweep()
	}
	first := keepUnended(t, harness.client, role)
	second := keepUnended(t, harness.client, role)
	filter, err := json.Marshal(bus.KeptTopicPrefix + ">")
	if err != nil {
		t.Fatal(err)
	}
	read := proxy.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, fmt.Sprintf(`{"seq":%d,"next_by_subj":%s`, first+1, filter))
	t.Cleanup(read.Release)
	t.Logf("role %s's copies at %d and %d are stored after the first pass; the next pass's walk reads the first, and its read past it waits at the proxy", role, first, second)
	ctx := testwait.Context(t)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		sweepPassEnded(ctx, harness.config, sweep)
	}()
	testwait.Receive(t, "the pass's walk to send its read past the first copy", read.Held())
	if err := harness.client.Connection().ForceReconnect(); err != nil {
		t.Fatalf("reconnect the listener's connection in place while the walk's read waits: %v", err)
	}
	testwait.Eventually(t, "the pass's walk to fail with its read lost", func() bool {
		return len(linesIn(harness.logs.String(), sweepWalkFailedLine, nil)) != 0
	})
	// The drain the pass hands the role to reads the kept prefix past the first copy too, and the
	// pass waits for that drain, so the proxy holds no read once the walk's has failed.
	read.Release()
	testwait.Receive(t, "the pass whose walk lost its read with its connection to return", returned)
	lines := linesIn(harness.logs.String(), sweepWalkFailedLine, nil)
	if len(lines) != 1 || lines[0]["level"] != "WARN" {
		t.Fatalf("the pass logged %v, want one WARN that its walk could not read the kept copies", lines)
	}
	t.Logf("the pass's walk failed with its context live: %v", lines[0]["error"])
	return harness, sweep, first, second
}
