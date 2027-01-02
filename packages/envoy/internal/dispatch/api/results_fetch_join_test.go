package api

import (
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

func pullsCheckedAt(at time.Time) delivery.CommitPulls {
	return delivery.CommitPulls{Heads: []delivery.PullRequestHead{{Repo: parityRepo, Number: 61, HeadSHA: unheadedCommit, CheckedAt: &at}}}
}

func TestEachReadOfALandedFetchChangesOnlyItsOwnCopy(t *testing.T) {
	t.Parallel()
	landed := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	stamped := landed.Add(time.Minute)
	key := flightKeyOf(parityRepo, unheadedCommit)

	t.Run("the leader stamps its read time on its answer after landing it, and each joiner takes the landed time", func(t *testing.T) {
		t.Parallel()
		var flights commitPullFlights
		flight, leads := flights.lead(key)
		if !leads {
			t.Fatal("the first read of the pair leads no fetch")
		}
		leader := commitPullRead{repo: parityRepo, sha: unheadedCommit, pulls: pullsCheckedAt(landed), fetched: true}
		flights.land(t.Context(), key, flight, landed, leader.pulls, nil, true)
		if _, err := (&comparisonReader{}).pullsOf(t.Context(), parityRepo, unheadedCommit, stamped, leader); err != nil {
			t.Fatalf("the leader's own answer holds the error %v", err)
		}
		taken := flight.taken()
		if got := taken.Heads[0].CheckedAt; got == nil || !got.Equal(landed) {
			t.Errorf("a joiner takes the read time %v, want the landed %v: the leader's stamp reached the landed answer", got, landed)
		}
		taken.Heads[0].CheckedAt = &stamped
		if got := flight.taken().Heads[0].CheckedAt; got == nil || !got.Equal(landed) {
			t.Errorf("the next joiner takes the read time %v, want the landed %v: one joiner's change reached the landed answer", got, landed)
		}
	})

	t.Run("the leader stamps its read time on its answer while a joiner copies the landed answer", func(t *testing.T) {
		t.Parallel()
		var flights commitPullFlights
		flight, _ := flights.lead(key)
		joined, leads := flights.lead(key)
		if leads || joined != flight {
			t.Fatal("the second read of the pair leads a fetch of its own, want it to find the first read's")
		}
		joiner := commitPullRead{repo: parityRepo, sha: unheadedCommit, flight: joined}
		var copying sync.WaitGroup
		copying.Go(func() { (&comparisonReader{server: &server{}}).join(t.Context(), &joiner) })
		leader := commitPullRead{repo: parityRepo, sha: unheadedCommit, pulls: pullsCheckedAt(landed), fetched: true}
		flights.land(t.Context(), key, flight, landed, leader.pulls, nil, true)
		if _, err := (&comparisonReader{}).pullsOf(t.Context(), parityRepo, unheadedCommit, stamped, leader); err != nil {
			t.Fatalf("the leader's own answer holds the error %v", err)
		}
		copying.Wait()
		if !joiner.fetched {
			t.Fatal("the joiner took no answer from the landed fetch")
		}
		if got := joiner.pulls.Heads[0].CheckedAt; got == nil || !got.Equal(landed) {
			t.Errorf("the joiner took the read time %v, want the landed %v", got, landed)
		}
	})
}

func TestAFetchThatLandsNoAnswerLeavesThePairToTheNextRead(t *testing.T) {
	t.Parallel()
	key := flightKeyOf(parityRepo, unheadedCommit)
	var flights commitPullFlights
	cut, _ := flights.lead(key)
	flights.land(t.Context(), key, cut, time.Now(), delivery.CommitPulls{}, nil, false)
	if found := flights.find(key); found != nil {
		t.Error("a fetch that landed no answer is still registered, so a read planned after it waits on it for nothing")
	}
	next, leads := flights.lead(key)
	if !leads || next == cut {
		t.Fatal("the next read of the pair finds the fetch that landed no answer, want it to lead its own")
	}
	flights.land(t.Context(), key, next, time.Now(), delivery.CommitPulls{}, nil, true)
	flights.leave(key, cut)
	if found := flights.find(key); found != next {
		t.Error("the next read's whole answer is not registered once the first read leaves, want it held until its own read leaves")
	}
}
