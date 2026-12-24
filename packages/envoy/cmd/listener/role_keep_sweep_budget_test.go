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

const sweepSlowReadLine = "listener kept role sweep read a lane slowly, so it spaces the rest of this pass's stretch reads further apart"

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

// TestASlowStretchReadSpacesTheRestOfThePassAndItsCopiesStillEnd holds a pass's first read of a
// lane by subject at a proxy for 1.2 s, with the listener's own read pacer. The server must
// receive the pass's next read of the lane at least twice the base spacing after the slow read
// ended, the pass must log the lane, the read's duration and the new spacing, and each of the
// lane's copies must still end. The control row, with no read held, shows the server receives
// the two reads closer together than that.
func TestASlowStretchReadSpacesTheRestOfThePassAndItsCopiesStillEnd(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		slow bool
	}{
		{name: "control: no read held, the two reads arrive close together"},
		{name: "the first read held 1.2 s", slow: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			proxy := testnats.StartProxy(t, url)
			rig := newHourRigOn(t, proxy.URL())
			const role, sender = "sweep-slow-read", "ses_sweep_slow_read_sender"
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
			if row.slow {
				read := proxy.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, `"next_by_subj":`+string(subject))
				t.Cleanup(read.Release)
				ended := make(chan struct{})
				go func() {
					defer close(ended)
					sweepPassEnded(rig.ctx, cfg, newKeptRoleSweep())
				}()
				testwait.Receive(t, "the pass's first read of role "+role+"'s lane by subject", read.Held())
				time.Sleep(roleKeepSlowRead + 200*time.Millisecond)
				read.Release()
				testwait.Receive(t, "the pass to end", ended)
			} else {
				sweepAgain(t, cfg, newKeptRoleSweep())
			}
			got := starts()
			if len(got) < 2 {
				t.Fatalf("the server received %d reads of role %s's lane by subject, want two, one for each copy", len(got), role)
			}
			gap := got[1].Sub(got[0])
			t.Logf("the server received the lane's second read %v after its first", gap)
			lines := linesIn(rig.listeners[0].harness.logs.String(), sweepSlowReadLine, map[string]any{"role": role})
			if !row.slow {
				if gap >= 2*roleKeepReadSpacing || len(lines) != 0 {
					t.Fatalf("with no read held the second read came %v after the first and the pass logged %v, want under %v and no line", gap, lines, 2*roleKeepReadSpacing)
				}
				return
			}
			if gap < 2*roleKeepReadSpacing {
				t.Errorf("after a read that took over %v the pass's next read reached the server %v later, want at least %v", roleKeepSlowRead, gap, 2*roleKeepReadSpacing)
			}
			if len(lines) == 0 {
				t.Fatalf("the pass whose read of role %s's lane took over %v logged no line that it spaces its reads further apart", role, roleKeepSlowRead)
			}
			for _, held := range stuck {
				rig.waitDeadLetter(held)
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

const sweepStretchReadsSeries = "test_role_kept_sweep_stretch_reads"
