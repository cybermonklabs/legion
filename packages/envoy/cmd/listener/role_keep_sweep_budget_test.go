package main

import (
	"fmt"
	"testing"
	"time"
)

// TestAFirstPassOverManyStuckLanesSpendsItsReadBudgetAndEndsEveryCopyOverLaterPasses keeps one
// session copy whose keep ended on each of eight lanes, with no record and a budget of six reads a
// pass. Each pass may make at most six reads of the lanes' stretches; together the passes must
// end every copy with its dead letter.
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
		reads := rig.count(sweepStretchReadsSeries) - before
		t.Logf("pass %d made %d stretch reads; %d of %d copies have their dead letter", pass, reads, ended(), lanes)
		if reads > budget {
			t.Fatalf("pass %d made %d reads of the lanes' stretches, want at most its budget of %d", pass, reads, budget)
		}
	}
	for _, held := range stuck {
		rig.waitDeadLetter(held)
	}
}

const sweepStretchReadsSeries = "test_role_kept_sweep_stretch_reads"
