package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

func TestReadOnlyBranchApplicationStoresNoAnswer(t *testing.T) {
	t.Parallel()
	_, database, served := resultsGitHubServed(t, map[string]bool{parityRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	now := served.resultsNow()
	var branches delivery.Branches
	if branch, read, _ := branches.DefaultBranchOf(t.Context(), served.deps.GitHub, parityRepo, now); read != delivery.RepositoryReadable || branch != "main" {
		t.Fatalf("resolved branch = %q, read = %v", branch, read)
	}
	var carry delivery.BranchCarry
	fetched := branches.PrefetchDefaultBranchCommit(t.Context(), database.Pool, served.deps.GitHub,
		delivery.HeadAnswers{}, &carry, parityRepo, "main", headCommit, now)
	if fetched == nil {
		t.Fatal("the cold default-branch comparison was not fetched")
	}
	answer, _ := branches.ApplyCommitOnBranch(t.Context(), database.Pool, served.deps.GitHub,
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
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	now := served.resultsNow()
	var branches delivery.Branches
	if branch, read, _ := branches.DefaultBranchOf(t.Context(), served.deps.GitHub, parityRepo, now); read != delivery.RepositoryReadable || branch != "main" {
		t.Fatalf("resolved branch = %q, read = %v", branch, read)
	}
	fetched := branches.PrefetchDefaultBranchCommit(t.Context(), database.Pool, served.deps.GitHub,
		delivery.HeadAnswers{}, nil, parityRepo, "main", headCommit, now)
	if fetched == nil {
		t.Fatal("the cold default-branch comparison was not fetched")
	}
	if got := parityRows(t, database); len(got) != 0 {
		t.Fatalf("the pure fetch stored %v", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	answer, _ := branches.ApplyCommitOnBranch(ctx, database.Pool, served.deps.GitHub,
		delivery.HeadAnswers{}, nil, parityRepo, "main", headCommit, now, fetched)
	if answer != delivery.BranchUnknown {
		t.Errorf("cancelled branch application = %v, want unknown", answer)
	}
	if got := parityRows(t, database); len(got) != 0 {
		t.Errorf("the cancelled application stored %v", got)
	}
}
