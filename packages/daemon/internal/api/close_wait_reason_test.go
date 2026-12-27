package api_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func TestStateNamesTheTasksThatStillNeedAnIndependentPass(t *testing.T) {
	t.Parallel()
	st := testpg.CloneStore(t, "legion_api_test")
	handler := api.NewServer("127.0.0.1", 8437, api.Options{State: pullRequestsState{}, StateTransactions: st.Pool(), OperatorToken: pullRequestsOperator}).Handler
	records := record.NewStore()
	const key = "LEGION-407"
	const checkReason = "It waits in verifying, and its close waits for check c-after, which Dispatch answers no, fail."
	since := pullRequestsNow.Add(-time.Hour)
	for _, tc := range []struct {
		name  string
		check bool
		owed  []string
		want  string
	}{
		{name: "the stored wait with its task names removed", check: true, want: checkReason},
		{name: "the stored wait names both tasks", check: true, owed: []string{"index-data", "publish-data"},
			want: checkReason + " It also needs a current independent pass for each of the tasks index-data and publish-data."},
		{name: "one task is the only hold", owed: []string{"publish-data"},
			want: "It waits in verifying, and its close waits for a current independent pass for task publish-data."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stored := record.StoredWait{Entered: since, IndependentPassesOwed: tc.owed}
			if tc.check {
				stored.Checks = []record.WaitCheck{{ID: "c-after", When: "after_merge", Answer: "no", Reason: "fail", Since: since}}
			}
			wait, err := json.Marshal(stored)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.TransactScoped(t.Context(), st.Pool(), "record a verifying issue", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
				_, err := recordtest.SeedAt(ctx, tx, records, record.Issue{Key: key, Tree: key, Project: pullRequestsProject, Title: key,
					Phase: phase.Verifying, Generation: 1, Status: "testing", Rank: "A", HandedOver: true, LastDispatchSeq: 1,
					Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", CloseWait: wait, CloseWaitSince: &since}, phase.Verifying)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			var state api.State
			if err := json.Unmarshal(stateServedAt(t, handler, "/legion/v1/state", api.DaemonAPIVersion()), &state); err != nil {
				t.Fatal(err)
			}
			issue, shown := state.Issues[key]
			if !shown || issue.Phase != phase.Verifying || issue.CloseWait == nil {
				t.Fatalf("state shows %s at %s with close wait %+v; want it in verifying with a close wait", key, issue.Phase, issue.CloseWait)
			}
			if issue.Why == nil || issue.Why.State != api.WhyWaiting || issue.Why.Reason != tc.want {
				t.Fatalf("state why for %s = %+v, want waiting with %q", key, issue.Why, tc.want)
			}
			t.Logf("state why for %s: %s", key, issue.Why.Reason)
		})
	}
}
