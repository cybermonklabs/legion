//go:build testhooks

package checkstest

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func WantEventSet(t *testing.T, what string, events []apitest.CheckStatesEvent, want ...apitest.StateWant) {
	t.Helper()
	got := make([]apitest.StateWant, 0, len(events))
	for _, event := range events {
		got = append(got, apitest.WantOf(event))
	}
	wanted := slices.Clone(want)
	compare := func(a, b apitest.StateWant) int {
		return cmp.Or(cmp.Compare(a.Check, b.Check), cmp.Compare(a.Head, b.Head), cmp.Compare(a.State, b.State), cmp.Compare(a.Reason, b.Reason))
	}
	slices.SortFunc(got, compare)
	slices.SortFunc(wanted, compare)
	if !slices.Equal(got, wanted) {
		t.Fatalf("%s: the events are %v, want %v in any order (%v)", what, got, wanted, apitest.EventLines(events))
	}
}

func PushHead(t *testing.T, database *store.Store, repo string, number int, before, sha, issue string, at time.Time) {
	t.Helper()
	attributed := issue
	head := delivery.PullRequestHead{
		Repo: repo, Number: number, HeadSHA: sha, HeadRef: "legion/work", BaseRef: "main", State: "open",
		IssueKey: &attributed, AttributionSource: "title", AttributionComplete: true, Title: "A change",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), EventAt: &at, FromEvent: true, Before: before,
	}
	if issue == "" {
		head.IssueKey, head.AttributionSource = nil, "none"
	}
	if err := delivery.UpsertPullRequestHead(context.Background(), database.Pool, nil, head); err != nil {
		t.Fatalf("write %s#%d at %.7s: %v", repo, number, sha, err)
	}
}
