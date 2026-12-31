//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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

const (
	MergedOrderF70 = "7070707070707070707070707070707070707070"
	MergedOrderF71 = "7171717171717171717171717171717171717171"
	MergedOrderM70 = "a070a070a070a070a070a070a070a070a070a070"
	MergedOrderM71 = "a071a071a071a071a071a071a071a071a071a071"
	MergedOrderT1  = "2026-11-20T11:00:00Z"
	MergedOrderT2  = "2026-11-20T12:00:00Z"
)

type MergedOrderPulls struct {
	mu    sync.Mutex
	Pulls map[string]map[string]any
}

func (p *MergedOrderPulls) Set(number int, pull map[string]any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Pulls[fmt.Sprint(number)] = pull
}

func (p *MergedOrderPulls) Serve(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	pull, held := p.Pulls[r.PathValue("number")]
	p.mu.Unlock()
	if !held {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
		return
	}
	body, err := json.Marshal(pull)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(body)
}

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

func WriteMergeWithNoTime(t *testing.T, database *store.Store, number int, head, issueKey string) {
	t.Helper()
	attributed := issueKey
	if err := delivery.UpsertPullRequestHead(context.Background(), database.Pool, nil, WithTestPullIDs(delivery.PullRequestHead{
		Repo: "acme/widgets", Number: number, HeadSHA: head, HeadRef: "legion/" + issueKey,
		BaseRef: "main", State: "merged", IssueKey: &attributed, AttributionSource: "title",
		AttributionComplete: true, Title: issueKey + ": a change",
		URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
	})); err != nil {
		t.Fatalf("store the merge of acme/widgets#%d: %v", number, err)
	}
	if _, err := database.Pool.Exec(context.Background(),
		`update pull_request_heads set attribution_rule = $3 where repo = $1 and number = $2`,
		"acme/widgets", number, delivery.AttributionRuleVersion-1); err != nil {
		t.Fatalf("judge acme/widgets#%d by the rule before this build's: %v", number, err)
	}
}
