//go:build testhooks

package legion_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/delivery"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
)

func TestAPlanOfAMergedPullRequestWaitsForEachIssueThatItTellsBeforeItChangesARow(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	rig := testserver.NewTaskWorkflowRig(t)
	rig.ServeRepositoryRead(repo)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	landed := testserver.NewRule7Issue(t, rig, "Its pull request landed through the one that the plan names")
	waiting := testserver.NewRule7Issue(t, rig, "Waits for the issue that landed")
	testserver.WriteRule7Issue(t, rig, waiting, map[string]any{"blocked_by": []string{landed}})
	at := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	named := delivery.PullRequestHead{
		Repo: repo, Number: 73, HeadSHA: apitest.TaskWorkflowHead, HeadRef: "deps/x", VerifiedHeadRepository: repo, BaseRef: "main",
		State: "merged", MergeCommitSHA: strings.Repeat("d1", 20), MergedAt: &at, PullRequestAuthor: "octocat",
		AttributionSource: "none", AttributionComplete: true, URL: "https://github.com/acme/widgets/pull/73", EventAt: &at, CheckedAt: &at,
	}
	through := named
	through.Number, through.URL, through.HeadRef = 72, "https://github.com/acme/widgets/pull/72", "work"
	through.HeadSHA, through.MergeCommitSHA = strings.Repeat("a1", 20), named.HeadSHA
	through.IssueKey, through.AttributionSource = &landed, "branch"
	for _, head := range []delivery.PullRequestHead{named, through} {
		if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, nil, apitest.WithTestPullIDs(head)); err != nil {
			t.Fatalf("store the merged pull request #%d: %v", head.Number, err)
		}
	}
	holder, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if err := store.LockOwner(t.Context(), holder, store.IssueOwner(waiting)); err != nil {
		t.Fatalf("hold %s: %v", waiting, err)
	}

	request := rig.RequestFor(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
		"source": "default", "generation": 1,
		"tasks": []map[string]any{{"id": "check", "role": "reviewer", "pull_request": named.Number}},
	})
	handler, pid := testserver.OneConnectionHandler(t, *api.ServerDepsForTest(rig.Served))
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, request)
		answers <- answer
	}()
	if early, answered := storetest.WaitForQueuedBehind(t, holder, pid, answers); answered {
		t.Fatalf("the plan's write did not wait for %s, which it tells of the merge: %d %s", waiting, early.Code, early.Body)
	}
	if holds, err := storetest.HoldsTransactionID(t.Context(), rig.Database, pid()); err != nil || holds {
		t.Fatalf("the plan's write holds a transaction id while it waits for %s = %t, %v; want false", waiting, holds, err)
	}
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatalf("release %s: %v", waiting, err)
	}
	apitest.WantStatus(t, "save the plan once "+waiting+" is free", apitest.AwaitResponse(t, answers), http.StatusOK)

	var told int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = $1 and type = $2 and actor->>'id' = $3`,
		waiting, model.IssueEligibilityChangedEventType, delivery.FinalizedEventActor.ID).Scan(&told); err != nil || told != 1 {
		t.Fatalf("the plan told %s of the merge %d times (%v), want once", waiting, told, err)
	}
}
