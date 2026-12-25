package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const sweepSlowReadLine = "listener kept role sweep ended this pass's stretch reads at a slow read"

// laneReadStarts records when the server receives each read by role's lane subject.
func laneReadStarts(t *testing.T, url, role string) func() []time.Time {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	subject, err := json.Marshal(bus.KeptRoleSubject(role))
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var starts []time.Time
	if _, err := conn.Subscribe("$JS.API.STREAM.MSG.GET."+bus.Stream, func(msg *natsgo.Msg) {
		if strings.Contains(string(msg.Data), `"next_by_subj":`+string(subject)) {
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
// and holds a pass's first read of the lane by subject at a proxy for 1.2 s, with the listener's
// own read pacer. That pass must name only the copy the slow read found and keep the rest of the
// lane open, log the lane and the read's duration, and the server must receive the listener's
// next read of the lane by subject no sooner than the pacer's hold after the slow one; later
// passes must still end every copy. The control row, with no read held, names all three copies
// in one pass and reads them closer together than the hold.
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
			subject, err := json.Marshal(bus.KeptRoleSubject(role))
			if err != nil {
				t.Fatal(err)
			}
			cfg := rig.listeners[0].cfg
			cfg.keptReads = newKeptReadPacer(roleKeepReadSpacing)
			sweep := newKeptRoleSweep()
			if row.slow {
				read := proxy.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, `"next_by_subj":`+string(subject))
				t.Cleanup(read.Release)
				ended := make(chan struct{})
				go func() {
					defer close(ended)
					sweepPassEnded(rig.ctx, cfg, sweep)
				}()
				testwait.Receive(t, "the pass's first read of role "+role+"'s lane by subject", read.Held())
				time.Sleep(roleKeepSlowRead + 200*time.Millisecond)
				read.Release()
				testwait.Receive(t, "the pass to end", ended)
			} else {
				sweepAgain(t, cfg, sweep)
			}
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
					t.Fatalf("with no read held the server received the lane's reads by subject at %v, want the second sooner than %v after the first", got, roleKeepReadSpacingMax)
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
				t.Fatalf("the server received %d reads of role %s's lane by subject, want the slow one and a later one", len(got), role)
			}
			if gap := got[1].Sub(got[0]); gap < roleKeepReadSpacingMax {
				t.Errorf("the server received the listener's next read of role %s's lane by subject %v after the slow one, want at least %v", role, gap, roleKeepReadSpacingMax)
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
// pass. The broker must see at most six reads by a lane's subject in any pass, and the passes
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
	t.Run("control: one read by a lane's subject counts one on the wire", func(t *testing.T) {
		if _, err := cfg.client.NextStoredMessage(rig.ctx, bus.KeptRoleSubject("sweep-budget-0"), 1); err != nil {
			t.Fatalf("read role sweep-budget-0's lane: %v", err)
		}
		if got := wire.count(cfg.client).laneReads; got != 1 {
			t.Fatalf("the wire counted %d reads by a lane's subject for the one the test sent, want 1", got)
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
	for pass := 1; pass <= 2*lanes && ended() < lanes; pass++ {
		before := rig.count(sweepStretchReadsSeries)
		sweepAgain(t, cfg, sweep)
		reads := wire.count(cfg.client)
		spent := rig.count(sweepStretchReadsSeries) - before
		t.Logf("pass %d: %d reads by a lane's subject on the wire, %d stretch reads counted; %d of %d copies have their dead letter", pass, reads.laneReads, spent, ended(), lanes)
		if reads.laneReads > budget || spent > budget {
			t.Fatalf("pass %d sent %d reads by a lane's subject and counted %d stretch reads, want at most its budget of %d", pass, reads.laneReads, spent, budget)
		}
	}
	for _, held := range stuck {
		rig.waitDeadLetter(held)
	}
}

// TestTheKeptPrefixWalksHopsAreSpacedByTheListenersPacer runs a pass that walks the kept prefix
// over at least eight kept messages stored since the last pass read through, with the listener's
// read pacer at 400 ms. The server must receive each hop of the walk at least 200 ms after the one
// before. The control row has no pacer: the server must receive two hops closer together than
// that, so the check can fail.
func TestTheKeptPrefixWalksHopsAreSpacedByTheListenersPacer(t *testing.T) {
	t.Parallel()
	const spacing, least, hops = 400 * time.Millisecond, 200 * time.Millisecond, 8
	for _, row := range []struct {
		name  string
		pacer *keptReadPacer
	}{
		{name: "control: no pacer"},
		{name: "the listener's pacer", pacer: newKeptReadPacer(spacing)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, url))
			cfg, client := harness.config, harness.client
			keepEnded(t, client, "sweep-walk-paced-before", 0)
			sweep := newKeptRoleSweep()
			sweepAgain(t, cfg, sweep)
			if sweep.through == 0 {
				t.Fatalf("the first pass read through no kept message, so the next pass lists the lanes rather than walks")
			}
			for i := range hops / 2 {
				keepEnded(t, client, fmt.Sprintf("sweep-walk-paced-%d", i), 0)
			}
			tap := tapStoredReads(t, url)
			cfg.keptReads = row.pacer
			sweepAgain(t, cfg, sweep)
			_, walk := tap.settled(t)
			if len(walk) < hops {
				t.Fatalf("UNKNOWN: the server received %d reads of the kept prefix (%+v), want at least %d, the kept messages stored since the first pass", len(walk), walk, hops)
			}
			closest := walk[1].at.Sub(walk[0].at)
			for i := 2; i < len(walk); i++ {
				closest = min(closest, walk[i].at.Sub(walk[i-1].at))
			}
			t.Logf("the server received %d hops of the walk, the closest two %v apart", len(walk), closest)
			if row.pacer == nil {
				if closest >= least {
					t.Fatalf("with no pacer the closest two hops of the walk reached the server %v apart, want under %v", closest, least)
				}
				return
			}
			if closest < least {
				t.Fatalf("with the listener's pacer at %v two hops of the walk reached the server %v apart, want at least %v", spacing, closest, least)
			}
		})
	}
}

const sweepStretchReadsSeries = "test_role_kept_sweep_stretch_reads"
