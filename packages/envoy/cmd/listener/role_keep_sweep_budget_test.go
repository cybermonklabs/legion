package main

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const sweepSlowReadLine = "listener kept role sweep read a lane slowly, so it spaces the rest of this pass's stretch reads further apart"

// TestASlowStretchReadSpacesTheRestOfThePassAndItsCopiesStillEnd holds a pass's first read of a
// lane by subject at a proxy for 1.2 s. The pass must space its later reads further apart, log
// the lane, the read's duration and the new spacing, and still end both of the lane's copies.
func TestASlowStretchReadSpacesTheRestOfThePassAndItsCopiesStillEnd(t *testing.T) {
	t.Parallel()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	rig := newHourRigOn(t, proxy.URL())
	const role, sender = "sweep-slow-read", "ses_sweep_slow_read_sender"
	stuck := []laneCopy{
		rig.keep(role, listenerCopy(role, sender, "the first copy no drain ended")),
		rig.keep(role, listenerCopy(role, sender, "the second copy no drain ended")),
	}
	rig.moveClock(roleKeepWindow + time.Minute)
	subject, err := json.Marshal(bus.KeptRoleSubject(role))
	if err != nil {
		t.Fatal(err)
	}
	read := proxy.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, `"next_by_subj":`+string(subject))
	t.Cleanup(read.Release)
	cfg := rig.listeners[0].cfg
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		sweepPassEnded(rig.ctx, cfg, newKeptRoleSweep())
	}()
	testwait.Receive(t, "the pass's first read of role "+role+"'s lane by subject", read.Held())
	time.Sleep(roleKeepSlowRead + 200*time.Millisecond)
	read.Release()
	testwait.Receive(t, "the pass to end", ended)
	lines := linesIn(rig.listeners[0].harness.logs.String(), sweepSlowReadLine, map[string]any{"role": role})
	if len(lines) == 0 {
		t.Fatalf("the pass whose read of role %s's lane took over %v logged no line that it spaces its reads further apart", role, roleKeepSlowRead)
	}
	if spacing := fmt.Sprint(lines[0]["spacing"]); spacing != fmt.Sprint(float64(roleKeepReadSpacing)) && spacing != roleKeepReadSpacing.String() {
		t.Errorf("the first slow read set the spacing to %s, want %v", spacing, roleKeepReadSpacing)
	}
	for _, held := range stuck {
		rig.waitDeadLetter(held)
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
