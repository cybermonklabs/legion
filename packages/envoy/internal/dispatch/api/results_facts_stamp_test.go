package api

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// A read-only refresh GitHub refuses stamps only a row a writer's refresh would stamp: a merged
// row the read holds only as an answer it does not store stays out of the answers a dry run lays,
// while the read itself still answers from it.
// If this test fails because it is brittle, delete it.
func TestARefusedReadOnlyRefreshLaysNoRowTheWriterLacks(t *testing.T) {
	t.Parallel()
	const (
		head  = "7a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a"
		merge = "7a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a"
	)
	options, counter := resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main", closeBehind(),
		gitHubRoute{pattern: "GET /repos/{owner}/{repo}/pulls/{number}", handler: func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		}})
	rig := closeServedRig(t, options, func() int { return len(counter.Requests()) })
	rig.open(t, "A held merged pull request GitHub refuses to refresh", ciCheckBlock("k1", ciCheckOrdinary))
	mergedAt := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	var held delivery.HeadAnswers
	held.Add(delivery.CommitPulls{Heads: []delivery.PullRequestHead{{
		Repo: closeCheckRepo, Number: 11, HeadSHA: head, HeadRef: "legion/work-2", BaseRef: "main", State: "merged",
		IssueKey: &rig.issue, AttributionComplete: true, MergeCommitSHA: merge, MergedAt: &mergedAt,
	}}})
	live := &liveFacts{server: rig.served, readOnly: true, trace: &factTrace{}, answers: held}
	before := len(counter.Requests())
	learned, _ := live.MergedPull(t.Context(), closeCheckRepo, 11)
	if !learned.found || learned.pull.MergeCommitSHA != merge {
		t.Errorf("the read answered %+v for the merged pull request it holds, want its merge %s", learned, merge)
	}
	if len(counter.Requests()) == before {
		t.Error("the read never asked GitHub to refresh the pull request")
	}
	_, laid, err := delivery.MergedPullRequestOf(t.Context(), rig.database.Pool, closeCheckRepo, 11, live.trace.stores)
	if err != nil {
		t.Fatal(err)
	}
	if laid {
		t.Error("the refused refresh laid a merged row that no writer's refresh would stamp")
	}
}
