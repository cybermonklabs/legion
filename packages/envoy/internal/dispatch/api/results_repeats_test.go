package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const branchCommitRead = "join branch_commit_reads"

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

// TestABranchAnswerIsReadOncePerKey checks that a results request reads each stored branch
// membership answer once, even when comparing both the result and the check against the branch.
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
	pool, now := served.deps.Store.Pool, served.resultsNow()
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
		t.Errorf("the request made %d stored branch membership reads for %d commits of one branch, want once each", reads, commits)
	}
}
