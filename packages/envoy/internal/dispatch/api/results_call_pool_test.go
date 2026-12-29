package api

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestALoneReadUsesUpToItsCap(t *testing.T) {
	testResultsCallPool(t, 1, 32)
}

func TestTheProcessKeepsItsResultsCallsUnderItsPool(t *testing.T) {
	testResultsCallPool(t, 3, 64)
}

func testResultsCallPool(t *testing.T, readers, want int) {
	t.Helper()
	_, database, served, github := readThroughGitHub(t, parityRepo)
	calls := &latencyCalls{counts: map[string]int{}}
	release := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	defer letGo()
	arrived := make(chan struct{}, 256)
	github.answers(func(_, commit string) string {
		defer calls.begin(commit)()
		arrived <- struct{}{}
		select {
		case <-release:
		case <-t.Context().Done():
		}
		return `[]`
	})
	answers := make(chan error, readers*40)
	for read := range readers {
		ctx, releaseRead, err := served.startResultsComputation(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer releaseRead()
		for index := range 40 {
			commit := fmt.Sprintf("%040x", 0x9000+read*100+index)
			go func() {
				pulls, err := served.deps.Attributor.ReadCommitPulls(ctx, database.Pool, served.deps.resultsGitHub(), nil, parityRepo, commit, time.Now())
				if len(pulls.Heads) != 0 && err == nil {
					err = fmt.Errorf("commit %s returned %d heads, want none", commit, len(pulls.Heads))
				}
				answers <- err
			}()
		}
	}
	for range want {
		testwait.Receive(t, "the bounded calls to reach GitHub", arrived)
	}
	testwait.Span(t, 500*time.Millisecond, "HTTP requests cannot run in a synctest bubble; a call past the pool must reach the stand-in before it is observable")
	peak := calls.maximum()
	letGo()
	for range readers * 40 {
		if err := testwait.Receive(t, "the commit-pulls read to answer after its call is released", answers); err != nil {
			t.Error(err)
		}
	}
	if peak != want {
		t.Errorf("results held %d GitHub page calls at once, want exactly %d", peak, want)
	}
}

func TestBranchComparesTakeTheirCallsFromThePool(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"default branch", "branch comparison", "merge comparison", "check runs"} {
		t.Run(kind, func(t *testing.T) {
			_, database, served := resultsGitHubServed(t, map[string]bool{parityRepo: true}, nil, "main", func(string, string) (int, string) { return http.StatusOK, "diverged" })
			ctx, releaseRead, err := served.startResultsComputation(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer releaseRead()
			pool := served.resultsCalls()
			for range cap(pool) {
				pool <- struct{}{}
			}
			defer func() {
				for len(pool) != 0 {
					<-pool
				}
			}()
			waiting, cancel := context.WithCancel(ctx)
			defer cancel()
			answered := make(chan struct{}, 1)
			go func() {
				switch kind {
				case "default branch":
					var branches delivery.Branches
					branches.DefaultBranchOf(waiting, served.deps.resultsGitHub(), parityRepo, time.Now())
				case "branch comparison":
					var branches delivery.Branches
					branches.ApplyCommitOnBranch(waiting, database.Pool, served.deps.resultsGitHub(), delivery.HeadAnswers{}, nil, parityRepo, "main", headCommit, time.Now(), nil)
				case "merge comparison":
					var branches delivery.Branches
					branches.CommitHolds(waiting, database.Pool, served.deps.resultsGitHub(), parityRepo, headCommit, mergeCommit, time.Now(), true)
				case "check runs":
					served.readCIRunPages(waiting, "acme", "widgets", headCommit, map[string]struct{}{})
				}
				answered <- struct{}{}
			}()
			testwait.Quiet(t, "a read while every process call is held", answered, 500*time.Millisecond, "the read crosses real HTTP and PostgreSQL boundaries, so a missing pool acquisition is observable only when it answers")
			cancel()
			testwait.Receive(t, "the canceled pool waiter to answer without a free slot", answered)
		})
	}
}

func TestResultsCallSlotWaitEndsWithItsContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		served := &server{}
		ctx, release, err := served.startResultsComputation(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		if releaseCall, err := delivery.TakeCallSlot(cancelled); err == nil {
			releaseCall()
			t.Fatal("a canceled read acquired a call")
		}
	})
}
