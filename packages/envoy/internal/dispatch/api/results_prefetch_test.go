package api

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Each stand-in waits for all three distinct commits before answering any. A serial fetch
// cannot finish this row; duplicates would also change the exact counts. Both credentials run
// against fresh equivalent stacks, with parityPair checking whole bodies and all read-only state.
func TestParallelResultsFetchesKeepReadOnlyParity(t *testing.T) {
	t.Parallel()
	for _, branch := range []bool{false, true} {
		t.Run(fmt.Sprintf("branch=%t", branch), func(t *testing.T) {
			t.Parallel()
			pair := newParityPair(t, fixtureAppPEM(t))
			verification, check := siblingChecks, "k1"
			if branch {
				verification, check = parityDefaultBranchCheck, "d1"
			}
			issue := pair.issue(t, "PFP", verification)
			for _, sha := range []string{behindHeadCommit, strayCommit, integrationCommit} {
				pair.record(t, issue, check, sha)
				// The same commit on a sibling check still gets just one discovery fetch.
				if !branch {
					pair.record(t, issue, "k3", sha)
				}
			}
			pair.each(func(stack *parityStack) {
				var mu sync.Mutex
				seen := map[string]int{}
				together := make(chan struct{})
				arrive := func(sha string) {
					mu.Lock()
					seen[sha]++
					if len(seen) == 3 && seen[sha] == 1 {
						close(together)
					}
					mu.Unlock()
					select {
					case <-together:
					case <-t.Context().Done():
					}
				}
				if branch {
					stack.github.answersCompare(func(_, sha string) (int, string) { arrive(sha); return http.StatusOK, "diverged" })
				} else {
					stack.github.answersPulls(func(sha string) string { arrive(sha); return parityOpenPull(61, headCommit, issue) })
				}
			})
			read := pair.read(t, issue, "three independent historical fetches")
			if branch {
				read.calls(t, parityCompare, 3)
			} else {
				read.calls(t, parityPulls, 3)
			}
			for _, result := range checkOf(t, read.writer, check).Results {
				standsAt(t, read.writer, check, result.ID, "the historical result", model.CommitOtherCommit, false)
			}
		})
	}
}

// Fetches complete in the reverse of the document's order. Only the document's first answer
// may claim and store the newly discovered head; the other fetch is discarded, not applied.
// If this test fails because it is brittle, delete it.
func TestSpeculativeCommitAnswersAreAppliedInDocumentOrder(t *testing.T) {
	t.Parallel()
	pair := newParityPair(t, fixtureAppPEM(t))
	issue := pair.issue(t, "ORD", siblingChecks)
	pair.record(t, issue, "k1", behindHeadCommit)
	pair.record(t, issue, "k3", headCommit)
	pair.each(func(stack *parityStack) {
		later := make(chan struct{})
		doneLater := sync.OnceFunc(func() { close(later) })
		stack.github.answersPulls(func(sha string) string {
			if sha == behindHeadCommit {
				select {
				case <-later:
				case <-t.Context().Done():
				}
				return parityOpenPull(61, headCommit, issue)
			}
			doneLater()
			return parityOpenPull(62, newHeadCommit, issue)
		})
	})
	read := pair.read(t, issue, "reverse-completing fetches")
	read.calls(t, parityPulls, 2)
	standsAtBasis(t, read.writer, "k3", pair.writer.ids[1], fmt.Sprintf("pull request 61 at %.7s", headCommit))
	rows := parityRows(t, pair.writer.rig.database)
	if len(rows) != 1 || !rows[fmt.Sprintf("pull request head %s#61 at %s, base main, open, issue %s", parityRepo, headCommit, issue)] {
		t.Errorf("ordered applications left %v, want only pull request 61", rows)
	}
}

func TestReadOnlyBranchApplicationStoresNoAnswer(t *testing.T) {
	t.Parallel()
	_, database, served := resultsGitHubServed(t, map[string]bool{parityRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, nil)
	now := served.resultsNow()
	if branch, read := served.branches.DefaultBranchOf(t.Context(), served.deps.GitHub, parityRepo, now); read != delivery.RepositoryReadable || branch != "main" {
		t.Fatalf("resolved branch = %q, read = %v", branch, read)
	}
	var carry delivery.BranchCarry
	fetched := served.branches.PrefetchDefaultBranchCommit(t.Context(), database.Pool, served.deps.GitHub,
		delivery.HeadAnswers{}, &carry, parityRepo, "main", headCommit, now)
	if fetched == nil {
		t.Fatal("the cold default-branch comparison was not fetched")
	}
	answer := served.branches.ApplyCommitOnBranch(t.Context(), database.Pool, served.deps.GitHub,
		delivery.HeadAnswers{}, &carry, parityRepo, "main", headCommit, now, fetched)
	if answer != delivery.BranchDoesNotCarry {
		t.Fatalf("read-only branch answer = %v, want no", answer)
	}
	if got := parityRows(t, database); len(got) != 0 {
		t.Errorf("a read-only branch application stored %v", got)
	}
}

func TestCancelledBranchApplicationDiscardsACompletedFetch(t *testing.T) {
	t.Parallel()
	_, database, served := resultsGitHubServed(t, map[string]bool{parityRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, nil)
	now := served.resultsNow()
	if branch, read := served.branches.DefaultBranchOf(t.Context(), served.deps.GitHub, parityRepo, now); read != delivery.RepositoryReadable || branch != "main" {
		t.Fatalf("resolved branch = %q, read = %v", branch, read)
	}
	fetched := served.branches.PrefetchDefaultBranchCommit(t.Context(), database.Pool, served.deps.GitHub,
		delivery.HeadAnswers{}, nil, parityRepo, "main", headCommit, now)
	if fetched == nil {
		t.Fatal("the cold default-branch comparison was not fetched")
	}
	if got := parityRows(t, database); len(got) != 0 {
		t.Fatalf("the pure fetch stored %v", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	answer := served.branches.ApplyCommitOnBranch(ctx, database.Pool, served.deps.GitHub,
		delivery.HeadAnswers{}, nil, parityRepo, "main", headCommit, now, fetched)
	if answer != delivery.BranchUnknown {
		t.Errorf("cancelled branch application = %v, want unknown", answer)
	}
	if got := parityRows(t, database); len(got) != 0 {
		t.Errorf("the cancelled application stored %v", got)
	}
}
