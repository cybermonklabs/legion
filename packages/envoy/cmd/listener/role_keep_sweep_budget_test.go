package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const sweepSlowReadLine = "listener kept role sweep ended this pass's stretch reads at a slow read"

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

// laneReadStarts records when the server receives each read of role's default lane by
// NextKeptMessage (keptLaneSearched).
func laneReadStarts(t *testing.T, url, role string) func() []time.Time {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	var mu sync.Mutex
	var starts []time.Time
	if _, err := conn.Subscribe("$JS.API.STREAM.INFO."+bus.Stream, func(msg *natsgo.Msg) {
		if lane, searched := keptLaneSearched(msg.Data); searched && lane == bus.KeptRoleSubject(role) {
			mu.Lock()
			starts = append(starts, time.Now())
			mu.Unlock()
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	return func() []time.Time {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(starts)
	}
}

// TestASlowStretchReadEndsThePassesStretchReadsAndItsCopiesStillEnd keeps three copies on a lane
// and holds the search that a pass's first stretch read of the lane sends (its read of the kept
// prefix from the stretch's start) at a proxy for 1.2 s, with the listener's own read pacer. The
// role's drain is held through that pass: a drain's read neither waits on the pacer nor holds it,
// so only the sweep's own reads show the hold. That pass must name only the copy the slow read
// found and keep the rest of the lane open, log the lane and the read's duration, and the server
// must receive the sweep's next read of the lane no sooner than the pacer's hold after the slow
// one; later passes must still end every copy. A read of the lane is counted by the filtered
// stream info it sends (keptLaneSearched), which no lane-head read sends. The control row, with no
// read held, names all three copies in one pass and reads them closer together than the hold.
func TestASlowStretchReadEndsThePassesStretchReadsAndItsCopiesStillEnd(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		slow bool
	}{
		{name: "control: no read held, the pass names every copy"},
		{name: "the first read held 1.2 s", slow: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			proxy := testnats.StartProxy(t, url)
			rig := newHourRigOn(t, proxy.URL())
			const role, sender = "sweep-slow-read", "ses_sweep_slow_read_sender"
			lane := keptLane{role: role}
			stuck := []laneCopy{
				rig.keep(role, listenerCopy(role, sender, "the first copy no drain ended")),
				rig.keep(role, listenerCopy(role, sender, "the second copy no drain ended")),
				rig.keep(role, listenerCopy(role, sender, "the third copy no drain ended")),
			}
			rig.moveClock(roleKeepWindow + time.Minute)
			starts := laneReadStarts(t, url, role)
			prefix, err := json.Marshal(bus.KeptTopicPrefix + ">")
			if err != nil {
				t.Fatal(err)
			}
			cfg := rig.listeners[0].cfg
			cfg.keptReads = newKeptReadPacer(roleKeepReadSpacing)
			release, held := cfg.roleKeepDrains.tryHold(role)
			if !held {
				t.Fatalf("hold role %s's drain through the first pass", role)
			}
			var letGo sync.Once
			letDrain := func() { letGo.Do(release) }
			t.Cleanup(letDrain)
			sweep := newKeptRoleSweep()
			if row.slow {
				read := proxy.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, `"next_by_subj":`+string(prefix))
				t.Cleanup(read.Release)
				ended := make(chan struct{})
				go func() {
					defer close(ended)
					sweepPassEnded(rig.ctx, cfg, sweep)
				}()
				testwait.Receive(t, "the search of the pass's first stretch read of role "+role+"'s lane", read.Held())
				time.Sleep(roleKeepSlowRead + 200*time.Millisecond)
				read.Release()
				testwait.Receive(t, "the pass to end", ended)
			} else {
				sweepAgain(t, cfg, sweep)
			}
			letDrain()
			var named []uint64
			for _, walked := range sweep.held.lanes[role][0] {
				named = append(named, walked.seq)
			}
			open, stillOpen := sweep.held.open[lane]
			t.Logf("after the first pass the sweep names %v of role %s's copies and holds the stretch %+v (open %v)", named, role, open, stillOpen)
			lines := linesIn(rig.listeners[0].harness.logs.String(), sweepSlowReadLine, map[string]any{"role": role})
			if !row.slow {
				if len(named) != len(stuck) || stillOpen || len(lines) != 0 {
					t.Fatalf("with no read held the pass names %v and holds the stretch %+v (open %v) and logged %v, want all %d copies named, no stretch and no line", named, open, stillOpen, lines, len(stuck))
				}
				if got := starts(); len(got) < 2 || got[1].Sub(got[0]) >= roleKeepReadSpacingMax {
					t.Fatalf("with no read held the server received the lane's reads at %v, want the second sooner than %v after the first", got, roleKeepReadSpacingMax)
				}
				return
			}
			if !slices.Equal(named, []uint64{stuck[0].sequence}) || !stillOpen || open.from != stuck[0].sequence+1 {
				t.Errorf("after the slow read the pass names %v and holds the stretch %+v (open %v), want only the copy at %d named and the stretch open from %d: the pass ends its stretch reads at a slow read", named, open, stillOpen, stuck[0].sequence, stuck[0].sequence+1)
			}
			if len(lines) == 0 {
				t.Errorf("the pass whose read of role %s's lane took over %v logged no line that it ends its stretch reads", role, roleKeepSlowRead)
			}
			ended := func() bool {
				for _, held := range stuck {
					if len(rig.deadLetters(held.item.SourceSession, held.item.EventID)) == 0 {
						return false
					}
				}
				return true
			}
			for pass := 2; pass <= 2*len(stuck) && !ended(); pass++ {
				sweepAgain(t, cfg, sweep)
			}
			for _, held := range stuck {
				rig.waitDeadLetter(held)
			}
			got := starts()
			if len(got) < 2 {
				t.Fatalf("the server received %d reads of role %s's lane, want the slow one and a later one", len(got), role)
			}
			if gap := got[1].Sub(got[0]); gap < roleKeepReadSpacingMax {
				t.Errorf("the server received the sweep's next read of role %s's lane %v after the slow one, want at least %v", role, gap, roleKeepReadSpacingMax)
			}
		})
	}
}

// TestASlowLaneHeadReadEndsThePassOnce holds a first pass's read of an unseen lane's last copy at a
// proxy for 1.2 s. The pass must log that it ended its stretch reads exactly once, for the one slow
// read. The control row, with no read held, logs no such line.
func TestASlowLaneHeadReadEndsThePassOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		lines int
	}{
		{name: "control: no read held"},
		{name: "the lane's last-copy read held 1.2 s", lines: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			proxy := testnats.StartProxy(t, url)
			harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, proxy.URL()))
			cfg := harness.config
			const role = "sweep-slow-head"
			keepUnended(t, harness.client, role)
			subject, err := json.Marshal(bus.KeptRoleSubject(role))
			if err != nil {
				t.Fatal(err)
			}
			ctx := testwait.Context(t)
			if row.lines != 0 {
				read := proxy.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, `"last_by_subj":`+string(subject))
				t.Cleanup(read.Release)
				ended := make(chan struct{})
				go func() {
					defer close(ended)
					sweepPassEnded(ctx, cfg, newKeptRoleSweep())
				}()
				testwait.Receive(t, "the pass's read of role "+role+"'s last copy", read.Held())
				time.Sleep(roleKeepSlowRead + 200*time.Millisecond)
				read.Release()
				testwait.Receive(t, "the pass to end", ended)
			} else {
				sweepAgain(t, cfg, newKeptRoleSweep())
			}
			if lines := linesIn(harness.logs.String(), sweepSlowReadLine, map[string]any{"role": role}); len(lines) != row.lines {
				t.Fatalf("the pass logged %d lines that it ended its stretch reads (%v), want %d", len(lines), lines, row.lines)
			}
		})
	}
}

// TestAFirstPassOverManyStuckLanesSpendsItsReadBudgetAndEndsEveryCopyOverLaterPasses keeps one
// session copy whose keep ended on each of eight lanes, with no record and a budget of six reads a
// pass. The broker must see at most six reads of a lane by NextKeptMessage that search the stream
// in any pass, counted by the filtered stream info each one sends (keptLaneSearched), and at least
// one for each lane over the passes, since a stretch read names each lane's copy; the passes
// together must end every copy with its dead letter.
func TestAFirstPassOverManyStuckLanesSpendsItsReadBudgetAndEndsEveryCopyOverLaterPasses(t *testing.T) {
	t.Parallel()
	const lanes, budget = 8, 6
	rig := newHourRig(t)
	stuck := make([]laneCopy, lanes)
	for i := range stuck {
		role := fmt.Sprintf("sweep-budget-%d", i)
		stuck[i] = rig.keep(role, listenerCopy(role, fmt.Sprintf("ses_sweep_budget_sender_%d", i), "a copy no drain ended before any pass recorded its state"))
	}
	rig.moveClock(roleKeepWindow + time.Minute)
	cfg := rig.listeners[0].cfg
	cfg.keptPassReadsMax = budget
	wire := watchTakeoverWire(t, rig.uri)
	t.Run("control: one stretch read of a lane counts one on the wire", func(t *testing.T) {
		lane := keptLane{role: "sweep-budget-0"}
		stored, _, _, err := readKeptLane(rig.ctx, cfg, lane, 1, bus.KeptSearch{}, keptReadSiteStretch)
		if err != nil || stored.Sequence != stuck[0].sequence {
			t.Fatalf("read role %s's lane as a stretch read does: the copy at %d (%v), want the copy at %d", lane.role, stored.Sequence, err, stuck[0].sequence)
		}
		if got := wire.count(cfg.client).laneReads; got != 1 {
			t.Fatalf("the wire counted %d reads of a lane for the one stretch read the test sent, want 1", got)
		}
	})
	sweep := newKeptRoleSweep()
	ended := func() int {
		n := 0
		for _, held := range stuck {
			if len(rig.deadLetters(held.item.SourceSession, held.item.EventID)) != 0 {
				n++
			}
		}
		return n
	}
	read := 0
	for pass := 1; pass <= 2*lanes && ended() < lanes; pass++ {
		before := rig.count(sweepStretchReadsSeries)
		sweepAgain(t, cfg, sweep)
		reads := wire.count(cfg.client)
		spent := rig.count(sweepStretchReadsSeries) - before
		read += reads.laneReads
		t.Logf("pass %d: %d reads of a lane on the wire, %d stretch reads counted; %d of %d copies have their dead letter", pass, reads.laneReads, spent, ended(), lanes)
		if reads.laneReads > budget || spent > budget {
			t.Fatalf("pass %d sent %d reads of a lane and counted %d stretch reads, want at most its budget of %d", pass, reads.laneReads, spent, budget)
		}
	}
	if read < lanes {
		t.Fatalf("the wire counted %d reads of a lane over the passes, want at least one for each of the %d lanes: a stretch read names each lane's copy", read, lanes)
	}
	for _, held := range stuck {
		rig.waitDeadLetter(held)
	}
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
			if sweep.through == 0 {
				t.Fatalf("the first pass read through no kept message, so the next pass lists the lanes rather than walks")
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
			t.Logf("the server received the walk's hops %+v; the last kept message is %d; the pass read through %d", walk, last, sweep.through)
			if row.slow {
				if len(walk) != 1 {
					t.Fatalf("the server received %d hops of the walk in the pass whose first hop took over %v, want only that one: the walk ends at a slow hop", len(walk), roleKeepSlowRead)
				}
				if sweep.through >= last || sweep.through < walk[0].start {
					t.Fatalf("the pass read through %d, want the slow hop's answer, at or past its start %d and before the last kept message %d", sweep.through, walk[0].start, last)
				}
				cfg.keptReads.mu.Lock()
				next := cfg.keptReads.next
				cfg.keptReads.mu.Unlock()
				if held := next.Sub(released); held < roleKeepReadSpacingMax-least {
					t.Fatalf("after the slow hop the pacer's next read is %v after the hop's answer was let through, want about %v: a slow hop holds the pacer", held, roleKeepReadSpacingMax)
				}
				endedAt := sweep.through
				sweepAgain(t, cfg, sweep)
				_, again := tap.settled(t)
				if len(again) < 2 || again[1].start != endedAt+1 || sweep.through < last {
					t.Fatalf("the next pass's hops are %+v and it read through %d, want it to read on from %d through %d", again[1:], sweep.through, endedAt+1, last)
				}
				return
			}
			if len(walk) < 4 {
				t.Fatalf("UNKNOWN: the server received %d hops of the walk (%+v), want at least 4, the kept messages stored since the first pass", len(walk), walk)
			}
			if sweep.through < last {
				t.Fatalf("the pass read through %d, want the last kept message %d: dense hops end no walk", sweep.through, last)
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
			through := sweep.through
			if through == 0 {
				t.Fatalf("the first pass read through no kept message, so the next pass lists the lanes rather than walks")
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
			if len(walk) != 0 || len(skipped) != 1 || sweep.through != through {
				t.Fatalf("with the floor read withheld the server received the walk's hops %+v, the pass logged %v and the sweep reads through %d; want no hop, one skipped-walk line and %d", walk, skipped, sweep.through, through)
			}
			sweepPassEnded(passCtx, cfg, sweep)
			if _, again := tap.settled(t); !slices.ContainsFunc(again, func(read keptPrefixRead) bool { return read.start == through+1 }) {
				t.Fatalf("the pass after the floor read is answered sent the walk's hops %+v, want one from %d", again, through+1)
			}
		})
	}
}

const sweepStretchReadsSeries = "test_role_kept_sweep_stretch_reads"
