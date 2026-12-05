package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestAnIssueCloseRetiresTheNamedTesterAndKeepsTheProductionChecker(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	now := time.Now().UTC()
	issue := record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Project: "LEGION", Title: "Close with a check",
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Phase: phase.Merging,
		Status: "in_progress", DispatchStatus: "in_progress", Generation: 1}
	putOutboxIssue(t, pool, records, issue)
	st := outboxTreeStore(t, pool, issue.Key)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue.Key, Repo: issue.Repo, Number: 42,
			Branch: claim.IssueBranch(issue.Key), Base: "main", HeadSHA: "head-42", State: record.PullRequestMerged,
			MergeSHA: "merged-42", MergedAt: now, Generation: int64(issue.Generation)})
	}); err != nil {
		t.Fatalf("record the merged pull request: %v", err)
	}

	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Store = st
	makeTester := func(agent claim.Agent) *supervise.Machine {
		t.Helper()
		token, err := claim.AgentToken("legion", issue.Key, agent)
		if err != nil {
			t.Fatal(err)
		}
		machine, made, err := sup.Create(ctx, supervise.Claim{Token: token, Project: "legion", Issue: issue.Key,
			Tree: issue.Key, TreeEpoch: 1, Role: claim.RoleTester, Generation: 1, State: supervise.StateIdle}, "")
		if err != nil || !made {
			t.Fatalf("create tester claim %s: made=%v, err=%v", token, made, err)
		}
		return machine
	}
	checking := makeTester(claim.Agent(claim.RoleTester))
	other := makeTester("test-agent")

	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), ProductionCheckRole: claim.RoleTester,
		ProductionCheckBound: time.Hour, Clock: func() time.Time { return now }}, quietLogger())
	fact := intake.DispatchIssue{Key: issue.Key, Seq: 1, Type: "issue.closed", Status: "done", Title: issue.Title, ResolvedRepo: issue.Repo}
	got, err := intake.ApplyFact(ctx, pool, "dispatch", "close-with-check", fact, engine)
	if err != nil || got.Refusal != nil {
		t.Fatalf("apply the close: refusal=%+v, err=%v", got.Refusal, err)
	}
	var row record.OutboxRow
	row.Issue, row.Kind = issue.Key, record.OutboxKindSupervise
	rows, err := pool.Query(ctx, `select id, payload, created_at from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'issue_close' and payload->>'role' = 'tester'`, issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pgx.CollectExactlyOneRow(rows, func(r pgx.CollectableRow) (struct{}, error) {
		return struct{}{}, r.Scan(&row.ID, &row.Payload, &row.CreatedAt)
	}); err != nil {
		t.Fatalf("want exactly one tester close row: %v", err)
	}

	runner := &outbox{log: quietLogger(), project: "legion", dispatchProject: "LEGION", pool: pool,
		records: records, supervisor: sup, trees: st, now: time.Now}
	if err := runner.execute(ctx, row); err != nil {
		t.Fatalf("execute the tester close row: %v", err)
	}
	if got := other.Claim().State; got != supervise.StateRetired {
		t.Errorf("named tester state = %s, want retired", got)
	}
	if got := checking.Claim().State; got != supervise.StateIdle {
		t.Errorf("spared tester state = %s, want idle", got)
	}
}

func TestAnIssueStopActsOnTheNamedAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		op     record.SuperviseOp
		status string
		want   supervise.ClaimState
	}{
		{"suspend", "backlog", supervise.StateSuspended},
		{"issue_close", record.DoneStatus, supervise.StateRetired},
	} {
		t.Run(string(tc.op), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			const key = "LEGION-208"
			issue := record.Issue{Key: key, Tree: key, Project: "LEGION", Title: "Close or suspend a named agent",
				Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Phase: phase.Implementing,
				Status: "in_progress", DispatchStatus: "in_progress", Generation: 1}
			putOutboxIssue(t, pool, records, issue)
			st := outboxTreeStore(t, pool)
			openIssue(t, st, "legion", key, treelifecycle.AuthorityWorkflow)
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			sup.deps.Store = st
			second := agentClaimToken(t, key, "implementer-2")
			machine := launchedClaimAs(t, sup, key, key, claim.RoleImplementer, "ses-implementer-2", second)
			runner := &outbox{log: quietLogger(), project: "legion", dispatchProject: "LEGION", pool: pool,
				records: records, supervisor: sup, trees: st, now: time.Now}

			issue.Status, issue.DispatchStatus = tc.status, tc.status
			if tc.op == "issue_close" {
				issue.Phase = phase.Done
			}
			putOutboxIssue(t, pool, records, issue)
			row := mustOutboxRow(t, key, record.SuperviseRequest{
				Op: tc.op, Tree: key, Role: claim.RoleImplementer, Claim: second, Generation: issue.Generation,
			}, time.Now())
			if err := runner.execute(ctx, row); err != nil {
				t.Fatal(err)
			}
			if got := machine.Claim().State; got != tc.want {
				t.Fatalf("%s after %s = %s, want %s", second, tc.op, got, tc.want)
			}
			if tc.op == "issue_close" {
				row := mustOutboxRow(t, key, record.IssueSuspend{
					Tree: key, Generation: issue.Generation, TreeGeneration: issue.Generation,
				}, time.Now())
				if err := runner.execute(ctx, row); err != nil {
					t.Fatalf("clean up the closed issue: %v", err)
				}
				if calls := rt.CallsOf("CleanupIssue"); len(calls) != 1 || calls[0].Issue != key {
					t.Fatalf("CleanupIssue calls = %+v, want one for %s", calls, key)
				}
				if next, err := st.OpenIssueLifecycle(ctx, "legion", key, treelifecycle.AuthorityWorkflow); err != nil || next.Epoch != 2 {
					t.Fatalf("issue lifecycle after its cleanup = %+v, %v; want epoch 2", next, err)
				}
			}
		})
	}
}
