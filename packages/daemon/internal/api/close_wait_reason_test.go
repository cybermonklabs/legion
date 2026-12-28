package api_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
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
	since := pullRequestsNow.Add(-time.Hour)
	for _, tc := range []struct {
		name  string
		check bool
		owed  []string
	}{
		{name: "the stored wait with its task names removed", check: true},
		{name: "the stored wait names both tasks", check: true, owed: []string{"index-data", "publish-data"}},
		{name: "one task is the only hold", owed: []string{"publish-data"}},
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
			if issue.Why == nil || issue.Why.State != api.WhyWaiting {
				t.Fatalf("state why for %s = %+v, want waiting", key, issue.Why)
			}
			if tc.check {
				checks := issue.CloseWait.Checks
				if len(checks) != 1 || checks[0].ID != "c-after" || checks[0].Answer != "no" {
					t.Errorf("close checks = %+v, want the failing check c-after", checks)
				}
			} else if len(issue.CloseWait.Checks) != 0 {
				t.Errorf("the issue is also held on checks: %+v", issue.CloseWait.Checks)
			}
			for _, task := range []string{"index-data", "publish-data"} {
				want := slices.Contains(tc.owed, task)
				if strings.Contains(issue.Why.Reason, task) != want {
					t.Errorf("close reason %q names task %s incorrectly, want present=%t", issue.Why.Reason, task, want)
				}
			}
			t.Logf("state why for %s: %s", key, issue.Why.Reason)
		})
	}
}
