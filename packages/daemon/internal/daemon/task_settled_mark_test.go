package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

func TestEachReadOfTheWorkflowRecordsWhetherAWorkersTaskIsSettled(t *testing.T) {
	t.Parallel()
	const issue, session = "LEGION-1", "ses-tester"
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(t.Context(), pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: issue, Title: "root", Phase: phase.Testing, Generation: 1, Status: "testing"})
	worker := supervise.Claim{Token: mustClaimToken(t, issue, claim.RoleTester), Project: "legion", Tree: issue, Issue: issue, Role: claim.RoleTester,
		State: supervise.StateIdle, Generation: 1, Session: session, SessionFile: "/sessions/tester.jsonl"}
	if _, err := st.PutClaim(t.Context(), worker); err != nil {
		t.Fatalf("seed the tester: %v", err)
	}
	var run string
	if err := pool.QueryRow(t.Context(), `with custody as (insert into task_issue_custody (issue) values ($1) returning team_run)
		insert into task_agent_launches (issue, task_key, attempt, launch, claim_token, team_run, session, process_generation)
		select $1, 'tests', gen_random_uuid(), 1, $2, team_run, $3, 1 from custody returning attempt::text`,
		issue, string(worker.Token), session).Scan(&run); err != nil {
		t.Fatalf("seed the tester's launch: %v", err)
	}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.store, sup.deps.Store = st, st
	w := &workflowRuntime{pool: pool, records: records, bootStore: st, outbox: &outbox{supervisor: sup}, log: quietLogger()}
	reported := func(status string) dispatch.WorkflowAttempt {
		return dispatch.WorkflowAttempt{ID: run, Current: true,
			Report: &report.Receipt{ID: "report-1", Issue: issue, Run: run, Launch: 1, Session: session, Status: status}}
	}
	for _, read := range []struct {
		name    string
		attempt dispatch.WorkflowAttempt
		open    bool
	}{
		{"no report", dispatch.WorkflowAttempt{ID: run, Current: true}, true},
		{"a report that Dispatch accepted", reported(report.Accepted), false},
		{"a report that was applied", reported(report.Applied), false},
		{"the same report again", reported(report.Applied), false},
		{"a report that was returned", reported(report.Returned), true},
		{"a workflow without the attempt, whose task was open", dispatch.WorkflowAttempt{ID: "another"}, true},
		{"another attempt that took the task over", dispatch.WorkflowAttempt{ID: run}, false},
		{"a workflow without the attempt, whose task was settled", dispatch.WorkflowAttempt{ID: "another"}, false},
	} {
		if err := w.settleTaskDeliveries(t.Context(), dispatch.WorkflowSnapshot{Issue: issue, Attempts: []dispatch.WorkflowAttempt{read.attempt}}); err != nil {
			t.Fatalf("%s: settle the task's launches: %v", read.name, err)
		}
		workers, err := store.ReadOnly(t.Context(), pool, "read the live workers", func(ctx context.Context, tx pgx.Tx) ([]record.TaskWorker, error) {
			return record.LiveTaskWorkers(ctx, tx, []string{issue})
		})
		if err != nil {
			t.Fatalf("%s: %v", read.name, err)
		}
		if open := len(workers) == 1; open != read.open {
			t.Errorf("%s: the workers with an open task = %+v, want the tester among them = %t", read.name, workers, read.open)
		}
	}
}
