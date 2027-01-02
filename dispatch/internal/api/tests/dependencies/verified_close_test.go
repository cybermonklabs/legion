//go:build testhooks

package dependencies_test

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func aCloseWaitsWhileItsTreeIsHeld(t *testing.T) {
	const branch = "main"
	rig := testserver.NewAfterMergeRig(t)
	issue := rig.Issue(t, "A close on checks", ":::check{#k1 when=\"default_branch\"}\nThe trunk builds.\n:::\n")
	rig.Github.Carry(branch, apitest.MergeCommit)
	rig.Github.SetPull(31, apitest.AfterMergePull(issue, 31, apitest.HeadCommit, "legion/work", branch, apitest.MergeCommit, "2026-11-20T12:00:00Z"), 0)
	apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 31, apitest.HeadCommit, issue, branch, apitest.MergeCommit)
	apitest.VerifyFixturePullRepository(t, rig.Database, "acme/widgets", 31)
	fail := apitest.RecordBranchResultAsPerson(t, rig.Handler, issue, "alice", apitest.ResultBody("k1", "fail", apitest.MergeCommit, map[string]any{"failed": 1, "run_branch": branch}))
	pass := apitest.RecordBranchResultAsPerson(t, rig.Handler, issue, "bob", apitest.ResultBody("k1", "pass", apitest.MergeCommit, map[string]any{"run_branch": branch}))
	apitest.WantStatus(t, "say that the pass supersedes the fail",
		apitest.DispatchRequest(t, rig.Handler, http.MethodPut, "/api/v2/results/"+pass.ID+"/supersession", apitest.SupersessionBody(fail.ID, "The repaired environment passed."), "alice"), http.StatusOK)
	if _, err := api.ServerReadCloseChecksForTest(rig.Served, t.Context(), issue, nil, false); err != nil {
		t.Fatal(err)
	}
	testserver.SettledResultsCut(t, rig.Database, rig.Served)

	timers := clocktest.New(time.Now())
	rig.Served.Deps.Clock = timers
	var asked atomic.Int32
	rig.Github.Mu.Lock()
	rig.Github.BeforeExactBranch = func() { asked.Add(1) }
	rig.Github.Mu.Unlock()
	body := map[string]any{"request_id": uuid.NewString(), "expected_revision": apitest.IssueLastSeq(t, rig.Database, issue)}
	closes := func() *http.Request {
		return apitest.NewDispatchRequest(t, http.MethodPost, "/api/v2/issues/"+issue+"/close", body, "alice")
	}
	holding := func() holder {
		return hold(t, rig.Database, func(ctx context.Context, tx pgx.Tx) error { return exclusive(issue).take(ctx, tx) })
	}
	const askedByAnAttempt = 2
	registry := metrics.New()
	api.ServerDepsForTest(rig.Served).TreeLocks.Trees = registry.NewFixedHistogram("trees", "The issue trees that each write needed.", []float64{1})

	held := holding()
	write := start(t, rig.Handler, closes(), nil)
	storetest.WaitForLockWaiters(t, held.tx, 1)
	timers.Advance(time.Minute)
	apitest.CloseCheckStatus(t, rig.Database, issue, "triage", false)
	held.release(t)
	apitest.WantStatus(t, "the close whose tree came free", write.answers(t), http.StatusOK)
	if asked.Load() <= askedByAnAttempt {
		t.Error("after its wait the close did not ask GitHub again")
	}
	if counted := string(registry.Text("trees")); !strings.Contains(counted, "\ntrees_sum 1\ntrees_count 1\n") {
		t.Errorf("the close, which started again after its wait and needed one tree, is counted as:\n%s", counted)
	}
	apitest.CloseCheckStatus(t, rig.Database, issue, "done", true)
}
