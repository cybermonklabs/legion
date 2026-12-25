package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const branchCommitRead = "from branch_commits"

func countedResults(t *testing.T, handler http.Handler, issue string) issueResults {
	t.Helper()
	response := countedGet(t, handler, "/api/v1/issues/"+issue+"/results")
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", issue, response.Code, response.Body.String())
	}
	return decodeBody[issueResults](t, response)
}

func countSent(statements []string, part string) int {
	count := 0
	for _, statement := range statements {
		if strings.Contains(statement, part) {
			count++
		}
	}
	return count
}

// TestABranchAnswerIsReadOncePerKey: a default_branch check of an issue with no merge compares
// with one basis, the default branch, whose answers for its results' commits the writers stored
// (delivery.RecordCommitOnBranch). The read reads each commit's branch_commits row once. A read
// that writes a row in between reads it again: the memo of the rows (delivery.ReadScope, which a
// read's context carries) drops a row it writes, whether a compare's answer or a merge's yes, and a
// read of it after the write is a statement of its own.
func TestABranchAnswerIsReadOncePerKey(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	sent := &sentStatements{}
	options := resultsGitHubOptions(t, map[string]bool{parityRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	options.store, options.tracer, options.identity = database, sent, headerIdentity(database)
	handler, _, _, served := newRegisteredTestServer(t, options)
	issue := issueInRepository(t, handler, "REPB", parityRepo, "A trunk check")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", parityDefaultBranchCheck)
	const commits = 3
	shas, ids := latencyResults(t, handler, issue.Key, "d1", commits)
	awaitBackgroundWrites(t, served)
	pool, github, now := served.deps.Store.Pool, served.deps.GitHub, served.resultsNow()
	tip := fmt.Sprintf("%040x", 0x1ff)
	if err := delivery.RecordDefaultBranch(t.Context(), pool, parityRepo, "main", now, "repository_read"); err != nil {
		t.Fatalf("store main as the default branch of %s: %v", parityRepo, err)
	}
	if _, accepted, err := delivery.RecordBranchTip(t.Context(), pool, parityRepo, "main", tip, now); err != nil || !accepted {
		t.Fatalf("store main's tip %.7s: accepted=%t, %v", tip, accepted, err)
	}
	for _, sha := range shas {
		if err := delivery.RecordCommitOnBranch(t.Context(), pool, parityRepo, "main", sha, false, tip, now); err != nil {
			t.Fatalf("store that main at %.7s does not hold %.7s: %v", tip, sha, err)
		}
	}
	sent.take()

	read := countedResults(t, handler, issue.Key)
	statements := sent.take()

	assertLatencyResults(t, read, "d1", ids, model.CommitOtherCommit)
	if reads := countSent(statements, branchCommitRead); reads != commits {
		t.Errorf("the read read branch_commits %d times for %d commits of one branch, want once each", reads, commits)
	}

	var branches delivery.Branches
	if branch, readable, err := branches.DefaultBranchOf(t.Context(), github, parityRepo, now); readable != delivery.RepositoryReadable || branch != "main" {
		t.Fatalf("the default branch of %s = %q, %v, %v, want main, readable", parityRepo, branch, readable, err)
	}
	for index, row := range []struct {
		name           string
		between, after func(ctx context.Context, commit string)
		want           delivery.BranchAnswer
	}{
		{"the walk writes the compare's answer, and reads the row again after it",
			func(context.Context, string) {},
			func(ctx context.Context, commit string) {
				if answer, err := branches.ApplyCommitOnBranch(ctx, pool, github, delivery.HeadAnswers{}, nil, parityRepo, "main", commit, now, nil); answer != delivery.BranchDoesNotCarry {
					t.Errorf("the second branch answer of %.7s = %v, %v, want the no the first wrote", commit, answer, err)
				}
			},
			delivery.BranchDoesNotCarry},
		{"a merge's write seeds the commit's yes between the prefetch and the walk",
			func(ctx context.Context, commit string) {
				if err := delivery.UpsertPullRequestHead(ctx, pool, nil, delivery.PullRequestHead{
					Repo: parityRepo, Number: 81, HeadSHA: fmt.Sprintf("%040x", 0x300), HeadRef: "legion/landed", BaseRef: "main",
					State: "merged", AttributionSource: "none", URL: "https://github.com/" + parityRepo + "/pull/81", MergeCommitSHA: commit,
				}); err != nil {
					t.Fatalf("record the merge that lands %.7s on main: %v", commit, err)
				}
			},
			func(context.Context, string) {},
			delivery.BranchCarries},
	} {
		ctx := delivery.WithReadScope(context.WithValue(t.Context(), countedRead{}, true), &delivery.ReadScope{})
		commit := fmt.Sprintf("%040x", 0x200+index)
		fetched := branches.PrefetchDefaultBranchCommit(ctx, pool, github, delivery.HeadAnswers{}, nil, parityRepo, "main", commit, now)
		if fetched == nil {
			t.Fatalf("%s: the prefetch of a commit no row answers compared nothing", row.name)
		}
		row.between(ctx, commit)
		if answer, err := branches.ApplyCommitOnBranch(ctx, pool, github, delivery.HeadAnswers{}, nil, parityRepo, "main", commit, now, fetched); answer != row.want {
			t.Errorf("%s: the branch answer of %.7s = %v, %v, want %v", row.name, commit, answer, err, row.want)
		}
		row.after(ctx, commit)
		if reads := countSent(sent.take(), branchCommitRead); reads != 2 {
			t.Errorf("%s: the read read branch_commits %d times, want twice: at the prefetch, and once after the write", row.name, reads)
		}
	}
}
