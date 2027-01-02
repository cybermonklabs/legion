package record

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestHolderClaimSlotsReadingUsesProcessLifetimeAndTheActualQueuedStart(t *testing.T) {
	t.Parallel()
	old := holderAt.Add(-2 * time.Hour)
	queued := holderAt.Add(-time.Hour)
	for _, row := range []struct {
		name        string
		state       supervise.ClaimState
		ended, owed bool
		want        HolderState
		since       time.Time
	}{
		{"live open turn beats its parked replacement", supervise.StateWorking, false, true, HolderWorking, old},
		{"dead open turn reads its queued replacement", supervise.StateWorking, true, true, HolderWorking, queued},
		{"dead open turn with no queued start is not work", supervise.StateWorking, true, false, HolderIdle, holderAt.Add(-30 * time.Minute)},
		{"live idle process with a parked replacement is idle", supervise.StateIdle, false, true, HolderIdle, holderAt.Add(-3 * time.Hour)},
		{"dead idle process with a queued replacement is working", supervise.StateIdle, true, true, HolderWorking, queued},
		{"a queued start survives launching", supervise.StateLaunching, false, true, HolderWorking, queued},
		{"a queued start survives registration", supervise.StateRegistered, false, true, HolderWorking, queued},
		{"a dead unready process with no queued start is not work", supervise.StateRegistered, true, false, HolderIdle, holderAt.Add(-3 * time.Hour)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			facts := holderFactsAt(phase.Implementing)
			c := HolderClaim{Issue: facts.Issue.Key, State: row.state, LastTurnStart: old, StartingSince: holderAt}
			if row.ended {
				c.ProcessEndedAt = holderAt.Add(-30 * time.Minute)
			}
			if row.owed {
				c.StartOwedSince = queued
			}
			HolderClaimFacts(&facts, []HolderClaim{c})
			state, since := HolderStateOf(facts)
			if state != row.want || since == nil || !since.Equal(row.since) {
				t.Fatalf("%s since %v, want %s since %s", state, since, row.want, row.since)
			}
		})
	}
}

func TestHolderClaimSlotsReadingReadsAnOwedStartAndDatesOnlyEndedTurns(t *testing.T) {
	t.Parallel()
	start, end := holderAt.Add(-2*time.Hour), holderAt.Add(-90*time.Minute)
	queued, ended := holderAt.Add(-3*time.Hour), holderAt.Add(-30*time.Minute)
	for _, row := range []struct {
		name  string
		state supervise.ClaimState
		open  bool
		owed  bool
		want  HolderState
		since time.Time
	}{
		{"an ended turn whose claim owes a start", supervise.StateWorking, true, true, HolderWorking, queued},
		{"an open turn dates no work after its process ends", supervise.StateWorking, true, false, HolderIdle, ended},
		{"a process already idle ends no turn when it dies", supervise.StateIdle, false, false, HolderIdle, end},
		{"a compacting process ends no turn when it dies", supervise.StateWorking, false, false, HolderIdle, end},
		{"a claim whose session ended owes a start", supervise.StateQueued, false, true, HolderWorking, queued},
		{"a failed claim owes no start", supervise.StateFailed, false, true, HolderIdle, end},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			facts := holderFactsAt(phase.Implementing)
			c := supervise.Claim{Issue: facts.Issue.Key, State: row.state, Generation: 2, LastTurnStart: start, LastTurnEnd: end,
				Locator: &runtime.Locator{Incarnation: "incarnation-2"}, ProcessEnded: supervise.EndedProcess{At: ended, Generation: 2, Incarnation: "incarnation-2"}}
			if row.open {
				c.LastTurnEnd = start.Add(-time.Minute)
			}
			if row.owed {
				c.StartOwedSince, c.StartOwedGeneration = queued, 2
			}
			HolderClaimFacts(&facts, HolderClaimsOf([]supervise.Claim{c}))
			state, since := HolderStateOf(facts)
			if state != row.want || since == nil || !since.Equal(row.since) {
				t.Fatalf("%s since %v, want %s since %s", state, since, row.want, row.since)
			}
		})
	}
}
