//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/delivery"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

func TestParallelResultsFetchesKeepReadOnlyParity(t *testing.T) {
	t.Parallel()
	branchChecks := apitest.ParityDefaultBranchCheck + "\n" +
		strings.ReplaceAll(apitest.ParityDefaultBranchCheck, "#d1", "#d2") + "\n" +
		strings.ReplaceAll(apitest.ParityDefaultBranchCheck, "#d1", "#d3")
	for _, row := range []struct {
		name, verification string
		checks             [3][]string
		branch             bool
	}{
		{"pull requests of commits", siblingChecks, [3][]string{{"k1", "k3"}, {"k1", "k3"}, {"k1", "k3"}}, false},
		{"branch comparisons of one check", apitest.ParityDefaultBranchCheck, [3][]string{{"d1"}, {"d1"}, {"d1"}}, true},
		{"branch comparisons of three checks", branchChecks, [3][]string{{"d1"}, {"d2"}, {"d3"}}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pair := newParityPair(t, apitest.FixtureAppPEM(t))
			issue := pair.Issue(t, "PFP", row.verification)
			for index, sha := range []string{behindHeadCommit, apitest.StrayCommit, apitest.IntegrationCommit} {
				for _, check := range row.checks[index] {
					pair.Record(t, issue, check, sha)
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
				if row.branch {
					stack.github.answersCompare(func(_, sha string) (int, string) { arrive(sha); return http.StatusOK, "diverged" })
				} else {
					stack.github.answersPulls(func(sha string) string { arrive(sha); return parityOpenPull(61, apitest.HeadCommit, issue) })
				}
			})
			read := pair.Read(t, issue, "three independent historical fetches")
			if row.branch {
				read.Calls(t, parityCompare, 3)
			} else {
				read.Calls(t, parityPulls, 3)
			}
			for _, checks := range row.checks {
				for _, result := range apitest.CheckOf(t, read.writer, checks[0]).Results {
					apitest.StandsAt(t, read.writer, checks[0], result.ID, "the historical result", model.CommitOtherCommit, false)
				}
			}
		})
	}
}

func TestBranchComparisonsOfARenamedRepositoryRunTogether(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, mergedUnder, want string
		renamed, withoutID      bool
	}{
		{name: "the repository has one name", mergedUnder: "acme/widgets", want: "yes"},
		{name: "the issue has the old name and its merge the new one", mergedUnder: crossedRenamed, want: "yes", renamed: true},
		{name: "the results do not carry the id of the renamed repository", mergedUnder: crossedRenamed, want: "no", renamed: true, withoutID: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewAfterMergeRig(t)
			if row.renamed {
				rig.Github.Rename("acme/widgets", crossedRenamed)
			}
			issue := crossedIssue(t, rig, "acme/widgets", "Results at many commits")
			merge := strings.Repeat("c1", 20)
			commits := []string{merge}
			for index := range 6 {
				commits = append(commits, strings.Repeat(fmt.Sprintf("d%d", index), 20))
			}
			rig.Github.Carry("main", commits...)
			rig.Github.Hold(merge, commits...)
			for index, commit := range commits[1:] {
				pass := rig.Record(t, issue, []string{"k5", "k6"}[index%2], "tester", "pass", commit)
				if row.withoutID {
					apitest.SeedExec(t, rig.Database, "store the result with no repository id, or with another repository's",
						`update check_results set commit_repository_id = $2 where id = $1::uuid`,
						pass, []any{nil, renameGuardTaker}[index/3])
				}
			}
			apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 70, afterMergeH1, issue, "main", merge)
			apitest.SeedExec(t, rig.Database, "store the merge under the name of its row",
				`update pull_request_heads set repo = $2 where number = $1`, 70, row.mergedUnder)

			var asked, open atomic.Int32
			together := make(chan struct{})
			meet := sync.OnceFunc(func() { close(together) })
			rig.Github.BeforeCompare = func() {
				asked.Add(1)
				defer open.Add(-1)
				if open.Add(1) > 1 {
					meet()
				}
				select {
				case <-together:
				case <-time.After(2 * time.Second):
				}
			}
			read := rig.Read(t, issue)
			for _, id := range []string{"k5", "k6"} {
				if stands := read[id].PassStands; stands.Answer != row.want {
					t.Errorf("%s answers %+v, want %s", id, stands, row.want)
				}
			}
			if row.withoutID {
				if asked := asked.Load(); asked != 0 {
					t.Errorf("GitHub was asked for %d comparisons that no answer uses, want 0", asked)
				}
				return
			}
			select {
			case <-together:
			default:
				t.Errorf("GitHub was asked for %d comparisons one after another, want those with the branch side by side", asked.Load())
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestSpeculativeCommitAnswersAreAppliedInDocumentOrder(t *testing.T) {
	t.Parallel()
	pair := newParityPair(t, apitest.FixtureAppPEM(t))
	issue := pair.Issue(t, "ORD", siblingChecks)
	pair.Record(t, issue, "k1", behindHeadCommit)
	pair.Record(t, issue, "k3", apitest.HeadCommit)
	pair.each(func(stack *parityStack) {
		later := make(chan struct{})
		doneLater := sync.OnceFunc(func() { close(later) })
		stack.github.answersPulls(func(sha string) string {
			if sha == behindHeadCommit {
				select {
				case <-later:
				case <-t.Context().Done():
				}
				return parityOpenPull(61, apitest.HeadCommit, issue)
			}
			doneLater()
			return parityOpenPull(62, apitest.NewHeadCommit, issue)
		})
	})
	read := pair.Read(t, issue, "reverse-completing fetches")
	read.Calls(t, parityPulls, 2)
	standsAtBasis(t, read.writer, "k3", pair.writer.ids[1], fmt.Sprintf("pull request 61 at %.7s", apitest.HeadCommit))
	rows := parityRows(t, pair.writer.rig.Database)
	if len(rows) != 1 || !rows[fmt.Sprintf("pull request head %s#61 at %s, base main, open, issue %s", parityRepo, apitest.HeadCommit, issue)] {
		t.Errorf("ordered applications left %v, want only pull request 61", rows)
	}
}

// A pull request that nobody holds waits for a repository id recorded after its read, so a read of
// GitHub that took long is stored under the time at which it began, not the time of its write.
func TestAFetchedCommitAnswerIsStoredUnderTheTimeOfItsRead(t *testing.T) {
	t.Parallel()
	pair := newParityPair(t, apitest.FixtureAppPEM(t))
	issue := pair.Issue(t, "PFT", siblingChecks)
	pair.Record(t, issue, "k1", apitest.HeadCommit)
	began := pair.clock.Now()
	pair.each(func(stack *parityStack) {
		stack.github.answersPulls(func(string) string {
			pair.clock.advance(20 * time.Second)
			return parityOpenPull(61, apitest.HeadCommit, issue)
		})
	})
	pair.writersRead(t, issue, "a read that GitHub answers twenty seconds later").Calls(t, parityPulls, 1)
	var checkedAt time.Time
	if err := pair.writer.rig.Database.Pool.QueryRow(t.Context(),
		`select checked_at from pull_request_heads where repo = $1 and number = 61`, parityRepo).Scan(&checkedAt); err != nil {
		t.Fatal(err)
	}
	if !checkedAt.Equal(began) {
		t.Errorf("the pull request is stored as read at %s, want %s, when its read began", checkedAt, began)
	}
}

func TestReadOnlyBranchApplicationStoresNoAnswer(t *testing.T) {
	t.Parallel()
	_, database, served := testserver.ResultsGitHubServed(t, map[string]bool{parityRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	now := api.ServerResultsNowForTest(served)
	if branch, read := api.ServerBranchesForTest(served).DefaultBranchOf(t.Context(), api.ServerDepsForTest(served).GitHub, api.ServerBranchWriteForTest(served), parityRepo, now); read != delivery.RepositoryReadable || branch != "main" {
		t.Fatalf("resolved branch = %q, read = %v", branch, read)
	}
	var carry delivery.BranchCarry
	fetched := api.ServerBranchesForTest(served).PrefetchDefaultBranchCommit(t.Context(), database.Pool, api.ServerDepsForTest(served).GitHub,
		delivery.HeadAnswers{}, &carry, parityRepo, "main", apitest.HeadCommit, now)
	if fetched == nil {
		t.Fatal("the cold default-branch comparison was not fetched")
	}
	answer, _ := api.ServerBranchesForTest(served).ObserveCommitOnBranch(t.Context(), nil, database.Pool, api.ServerDepsForTest(served).GitHub,
		delivery.HeadAnswers{}, &carry, parityRepo, "main", apitest.HeadCommit, now, fetched)
	if answer != delivery.BranchDoesNotCarry {
		t.Fatalf("read-only branch answer = %v, want no", answer)
	}
	if got := parityRows(t, database); len(got) != 0 {
		t.Errorf("a read-only branch application stored %v", got)
	}
}

func TestCancelledBranchApplicationDiscardsACompletedFetch(t *testing.T) {
	t.Parallel()
	_, database, served := testserver.ResultsGitHubServed(t, map[string]bool{parityRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	now := api.ServerResultsNowForTest(served)
	if branch, read := api.ServerBranchesForTest(served).DefaultBranchOf(t.Context(), api.ServerDepsForTest(served).GitHub, api.ServerBranchWriteForTest(served), parityRepo, now); read != delivery.RepositoryReadable || branch != "main" {
		t.Fatalf("resolved branch = %q, read = %v", branch, read)
	}
	fetched := api.ServerBranchesForTest(served).PrefetchDefaultBranchCommit(t.Context(), database.Pool, api.ServerDepsForTest(served).GitHub,
		delivery.HeadAnswers{}, nil, parityRepo, "main", apitest.HeadCommit, now)
	if fetched == nil {
		t.Fatal("the cold default-branch comparison was not fetched")
	}
	if got := parityRows(t, database); len(got) != 0 {
		t.Fatalf("the pure fetch stored %v", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	answer, _ := api.ServerBranchesForTest(served).ObserveCommitOnBranch(ctx, nil, database.Pool, api.ServerDepsForTest(served).GitHub,
		delivery.HeadAnswers{}, nil, parityRepo, "main", apitest.HeadCommit, now, fetched)
	if answer != delivery.BranchUnknown {
		t.Errorf("cancelled branch application = %v, want unknown", answer)
	}
	if got := parityRows(t, database); len(got) != 0 {
		t.Errorf("the cancelled application stored %v", got)
	}
}
