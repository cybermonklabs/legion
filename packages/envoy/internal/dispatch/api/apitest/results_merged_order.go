//go:build testhooks

package apitest

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MergedPull is GitHub's answer for a pull request of acme/widgets merged into main, whose title names issue.
func MergedPull(issue string, number int, head, merge, mergedAt string) map[string]any {
	const repo = "acme/widgets"
	repositoryID, pullID := TestPullIDs(repo, number)
	repository := map[string]any{"id": repositoryID, "full_name": repo}
	return map[string]any{
		"id": pullID, "number": number, "title": issue + ": a change", "body": "",
		"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", repo, number),
		"user":     map[string]any{"login": "alice"}, "labels": []any{},
		"state": "closed", "merged": true, "merged_at": mergedAt, "merge_commit_sha": merge,
		"created_at": "2026-11-20T09:00:00Z", "updated_at": mergedAt,
		"head": map[string]any{"ref": "legion/" + issue, "sha": head, "repo": repository},
		"base": map[string]any{"ref": "main", "repo": repository},
	}
}

func SeedJoinedPulls(t *testing.T, database *store.Store, inputIssue string, joinerIssue *string, joinerOpen bool) {
	t.Helper()
	for offset, pull := range []struct {
		number      int
		head, merge string
		issue       *string
	}{
		{1360, IntegrationCommit, MergeCommit, joinerIssue},
		{1358, HeadCommit, IntegrationCommit, &inputIssue},
		{1359, NewHeadCommit, IntegrationCommit, &inputIssue},
	} {
		mergedAt := MergedHeadsAt.Add(time.Duration(offset) * time.Second)
		repositoryID, pullID := TestPullIDs("acme/widgets", pull.number)
		row := delivery.PullRequestHead{
			Repo: "acme/widgets", Number: pull.number, HeadSHA: pull.head, BaseRef: "main", State: "merged",
			PullRepositoryID: repositoryID, PullRequestID: pullID,
			HeadRef: fmt.Sprintf("legion/%s.%d", inputIssue, pull.number), IssueKey: pull.issue,
			AttributionComplete: true, MergeCommitSHA: pull.merge, MergedAt: &mergedAt,
			// The webhook path names each pull's head repository (VerifiedHeadRepository) with the
			// event that carried it; these are branches of acme/widgets itself.
			VerifiedHeadRepository: "acme/widgets", EventAt: &mergedAt,
		}
		if pull.issue != nil {
			row.AttributionSource = "title"
		}
		if offset == 0 && joinerOpen {
			row.State, row.MergeCommitSHA, row.MergedAt = "open", "", nil
		}
		if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, row); err != nil {
			t.Fatalf("record pull request #%d: %v", pull.number, err)
		}
	}
}

func FinishJoinedPull(t *testing.T, database *store.Store) {
	t.Helper()
	SeedExec(t, database, "the joiner's merge into main", `update pull_request_heads
		set state = 'merged', merge_commit_sha = $1, merged_at = $2
		where repo = 'acme/widgets' and number = 1360`, MergeCommit, MergedHeadsAt)
}

type joinedMergeChainCase struct {
	Name            string
	hops            int
	closedDuplicate bool
	Pending         bool
}

var JoinedMergeChainCases = []joinedMergeChainCase{
	{Name: "closed duplicate", hops: 1, closedDuplicate: true},
	{Name: "two hops", hops: 2},
	{Name: "eight hops", hops: 8},
	{Name: "nine hops", hops: 9, Pending: true},
}

func (tc joinedMergeChainCase) Seed(t *testing.T, database *store.Store, issue string) string {
	t.Helper()
	const repo = "acme/widgets"
	SeedJoinedPulls(t, database, issue, nil, false)
	if tc.closedDuplicate {
		WriteHeadOnBase(t, database, repo, 1357, IntegrationCommit, "closed", "", "main")
	}
	commit := MergeCommit
	for hop := 2; hop <= tc.hops; hop++ {
		next := fmt.Sprintf("%040x", hop)
		WriteKnownMergeOnBase(t, database, repo, 1359+hop, commit, "", "main", next)
		commit = next
	}
	return commit
}

type matchingMergeHeadCase struct {
	Name, Merge, otherRepo string
}

var MatchingMergeHeadCases = []matchingMergeHeadCase{
	{Name: "own head", Merge: HeadCommit},
	{Name: "another repository", Merge: MergeCommit, otherRepo: "acme/tools"},
}

func (tc matchingMergeHeadCase) Seed(t *testing.T, database *store.Store, repo, issue string, number int) {
	t.Helper()
	// Recorded as the webhook path records it, with the head repository its event names, so the
	// pull's protection rests on that proof as in production.
	mergedAt := time.Date(2026, time.November, 20, 12, 0, 0, 0, time.UTC)
	if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, WithTestPullIDs(delivery.PullRequestHead{
		Repo: repo, Number: number, HeadSHA: HeadCommit, HeadRef: "legion/work", VerifiedHeadRepository: repo,
		BaseRef: "main", State: "merged", IssueKey: &issue, AttributionSource: "title", AttributionComplete: true,
		EventAt: &mergedAt, CheckedAt: &mergedAt, MergeCommitSHA: tc.Merge, MergedAt: &mergedAt,
	})); err != nil {
		t.Fatalf("record the merge of %s#%d: %v", repo, number, err)
	}
	if tc.otherRepo != "" {
		WriteHeadOnBase(t, database, tc.otherRepo, number+1, tc.Merge, "open", "", "main")
	}
}
