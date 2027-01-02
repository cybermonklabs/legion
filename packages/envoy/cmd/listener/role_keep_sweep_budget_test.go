package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// keptLaneSearched names the kept lane whose read by bus.Client.NextKeptMessage sent body to
// $JS.API.STREAM.INFO. Every such read whose lane holds a message past its start asks once, before
// it searches the stream, for the filtered info of the lane's own subject at offset 0; a read
// whose lane ends at or before its start ends at the lane's end and sends none. A stretch read and
// a drain's read both go through it. No other request sends that body: a lane-head or cursor read
// sends no stream info, a read of a subject's end asks at offset math.MaxInt32, and the lane
// listings name a wildcard.
func keptLaneSearched(body []byte) (string, bool) {
	var info struct {
		Filter string `json:"subjects_filter"`
		Offset *int   `json:"offset"`
	}
	if json.Unmarshal(body, &info) != nil || info.Offset == nil || *info.Offset != 0 {
		return "", false
	}
	if _, _, ok := bus.ParseKeptRoleSubject(info.Filter); !ok {
		return "", false
	}
	return info.Filter, true
}

// TestTheKeptPrefixWalkIsPacedByWhatEachHopCost runs a pass that walks the kept prefix over the
// kept messages stored since the last pass read through, with the listener's read pacer at 400 ms.
// Dense hops, each answered at the kept message right after its start, must not wait on the pacer:
// the server must receive two of them closer than 200 ms, and the pass must read through the last
// kept message (the control row). A hop that jumps past a run of 50 messages on no kept lane must
// make the next hop wait its turn: the server receives that next hop at least 200 ms after it,
// while two dense hops of the same pass still come closer. A hop the server answers after 1.2 s
// must end the walk at its answer: the pass reads through that answer and no further, the pacer
// is held 4 s from then, and the next pass reads on from there through the last kept message.
// With fewer hops than the row stores the check is UNKNOWN.
func TestTheKeptPrefixWalkIsPacedByWhatEachHopCost(t *testing.T) {
	t.Parallel()
	const spacing, least, run = 400 * time.Millisecond, 200 * time.Millisecond, 50
	prefix, err := json.Marshal(bus.KeptTopicPrefix + ">")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name      string
		far, slow bool
	}{
		{name: "control: dense hops"},
		{name: "a hop past a run of messages on no kept lane", far: true},
		{name: "a hop answered after 1.2 s", slow: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			proxy := testnats.StartProxy(t, url)
			harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, proxy.URL()))
			cfg, client := harness.config, harness.client
			ctx := testwait.Context(t)
			keepEnded(t, client, "sweep-walk-cost-before", 0)
			sweep := newKeptRoleSweep()
			sweepAgain(t, cfg, sweep)
			if sweep.mark.Sequence == 0 {
				t.Fatalf("the first pass read through no kept message, so the next pass walks from the stream's start, not past what the first pass read")
			}
			keepEnded(t, client, "sweep-walk-cost-1", 0)
			var beforeRun uint64
			if row.far {
				if beforeRun, err = client.LastStoredSequence(ctx, bus.KeptTopicPrefix+">"); err != nil {
					t.Fatal(err)
				}
				for range run {
					if _, err := client.JS().Publish(sweepBlockFiller, []byte("{}"), natsgo.Context(ctx)); err != nil {
						t.Fatalf("store a message on no kept lane: %v", err)
					}
				}
			}
			for i := range 3 {
				keepEnded(t, client, fmt.Sprintf("sweep-walk-cost-%d", i+2), 0)
			}
			last, err := client.LastStoredSequence(ctx, bus.KeptTopicPrefix+">")
			if err != nil {
				t.Fatal(err)
			}
			tap := tapStoredReads(t, url)
			cfg.keptReads = newKeptReadPacer(spacing)
			var released time.Time
			if row.slow {
				read := proxy.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, `"next_by_subj":`+string(prefix))
				t.Cleanup(read.Release)
				ended := make(chan struct{})
				go func() {
					defer close(ended)
					sweepPassEnded(ctx, cfg, sweep)
				}()
				testwait.Receive(t, "the walk's first hop", read.Held())
				time.Sleep(roleKeepSlowRead + 200*time.Millisecond)
				released = time.Now()
				read.Release()
				testwait.Receive(t, "the pass to end", ended)
			} else {
				sweepAgain(t, cfg, sweep)
			}
			_, walk := tap.settled(t)
			t.Logf("the server received the walk's hops %+v; the last kept message is %d; the pass read through %d", walk, last, sweep.mark.Sequence)
			if row.slow {
				if len(walk) != 1 {
					t.Fatalf("the server received %d hops of the walk in the pass whose first hop took over %v, want only that one: the walk ends at a slow hop", len(walk), roleKeepSlowRead)
				}
				if sweep.mark.Sequence >= last || sweep.mark.Sequence < walk[0].start {
					t.Fatalf("the pass read through %d, want the slow hop's answer, at or past its start %d and before the last kept message %d", sweep.mark.Sequence, walk[0].start, last)
				}
				cfg.keptReads.mu.Lock()
				next := cfg.keptReads.next
				cfg.keptReads.mu.Unlock()
				if held := next.Sub(released); held < roleKeepReadSpacingMax-least {
					t.Fatalf("after the slow hop the pacer's next read is %v after the hop's answer was let through, want about %v: a slow hop holds the pacer", held, roleKeepReadSpacingMax)
				}
				endedAt := sweep.mark.Sequence
				sweepAgain(t, cfg, sweep)
				_, again := tap.settled(t)
				if len(again) < 2 || again[1].start != endedAt+1 || sweep.mark.Sequence < last {
					t.Fatalf("the next pass's hops are %+v and it read through %d, want it to read on from %d through %d", again[1:], sweep.mark.Sequence, endedAt+1, last)
				}
				return
			}
			if len(walk) < 4 {
				t.Fatalf("UNKNOWN: the server received %d hops of the walk (%+v), want at least 4, the kept messages stored since the first pass", len(walk), walk)
			}
			if sweep.mark.Sequence < last {
				t.Fatalf("the pass read through %d, want the last kept message %d: dense hops end no walk", sweep.mark.Sequence, last)
			}
			farHop := -1
			if row.far {
				farHop = slices.IndexFunc(walk, func(read keptPrefixRead) bool { return read.start == beforeRun+1 })
				if farHop < 0 || farHop+1 >= len(walk) || walk[farHop+1].start <= beforeRun+run {
					t.Fatalf("the server received no hop from %d past the run of %d messages on no kept lane: %+v", beforeRun+1, run, walk)
				}
				if gap := walk[farHop+1].at.Sub(walk[farHop].at); gap < least {
					t.Fatalf("the hop after the one that jumped the run reached the server %v after it, want at least %v: a far hop makes the next wait on the pacer", gap, least)
				}
			}
			closest := time.Duration(1<<63 - 1)
			for i := 1; i < len(walk); i++ {
				if i-1 != farHop {
					closest = min(closest, walk[i].at.Sub(walk[i-1].at))
				}
			}
			if closest >= least {
				t.Fatalf("the closest two dense hops of the walk reached the server %v apart, want under %v: a dense hop does not wait on the pacer", closest, least)
			}
		})
	}
}

// TestAPassThatCannotReadTheFloorDoesNotWalk withholds a pass's read of the read floor (its
// start-time read) at a proxy until the client gives it up, with kept messages stored since the
// last pass read through. That pass must send the server no hop of the walk, log that it did not
// walk, and leave the sweep reading through where it did; the next pass, with the floor read
// answered, walks from there. The control row withholds nothing: the same pass walks.
func TestAPassThatCannotReadTheFloorDoesNotWalk(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		withhold bool
	}{
		{name: "control: the floor read is answered"},
		{name: "the floor read is withheld", withhold: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			proxy := testnats.StartProxy(t, url)
			harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, proxy.URL(), bus.WithRequestWait(2*time.Second)))
			cfg, client := harness.config, harness.client
			passCtx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			keepEnded(t, client, "sweep-floor-unread-before", 0)
			sweep := newKeptRoleSweep()
			sweepPassEnded(passCtx, cfg, sweep)
			through := sweep.mark.Sequence
			if through == 0 {
				t.Fatalf("the first pass read through no kept message, so the next pass walks from the stream's start, not past what the first pass read")
			}
			keepEnded(t, client, "sweep-floor-unread-after", 0)
			tap := tapStoredReads(t, url)
			if row.withhold {
				read := proxy.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, `"start_time"`)
				t.Cleanup(read.Release)
				sweepPassEnded(passCtx, cfg, sweep)
				read.Release()
			} else {
				sweepPassEnded(passCtx, cfg, sweep)
			}
			reads, walk := tap.settled(t)
			skipped := linesIn(harness.logs.String(), "listener kept role sweep could not read the read floor, so this pass does not walk the kept copies", nil)
			t.Logf("through %d; the server received %d stored-message reads, the walk's %+v; skipped lines %v", through, reads, walk, skipped)
			if reads == 0 {
				t.Fatalf("UNKNOWN: the server tap saw no stored-message read during the pass")
			}
			if !row.withhold {
				if !slices.ContainsFunc(walk, func(read keptPrefixRead) bool { return read.start == through+1 }) || len(skipped) != 0 {
					t.Fatalf("with the floor read answered the server received the walk's hops %+v and the pass logged %v, want a hop from %d and no skipped walk", walk, skipped, through+1)
				}
				return
			}
			if len(walk) != 0 || len(skipped) != 1 || sweep.mark.Sequence != through {
				t.Fatalf("with the floor read withheld the server received the walk's hops %+v, the pass logged %v and the sweep reads through %d; want no hop, one skipped-walk line and %d", walk, skipped, sweep.mark.Sequence, through)
			}
			sweepPassEnded(passCtx, cfg, sweep)
			if _, again := tap.settled(t); !slices.ContainsFunc(again, func(read keptPrefixRead) bool { return read.start == through+1 }) {
				t.Fatalf("the pass after the floor read is answered sent the walk's hops %+v, want one from %d", again, through+1)
			}
		})
	}
}
