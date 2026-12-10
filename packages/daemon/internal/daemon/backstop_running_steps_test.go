package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A release arms a backstop for the released worker of each running step of its issue
// (outbox.armBackstops over workflow.OpenWorkers): LEGION-208, in implementing with task a at the
// implementer's step and task b at the reviewer's, has both its released implementer and its
// released reviewer armed, each once. A plan of two tasks cannot be registered in this release,
// so the rows are written through the record directly; the arming reads no walk.
//
// The fault it catches is an arming that reaches the first running step alone (its control: the
// loop over the first open worker only).
func TestAReleaseArmsABackstopForTheWorkerOfEachRunningStep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U",
		LastDispatchSeq: 1}
	putOutboxIssue(t, pool, records, issue)
	v := record.PlanVersion{Issue: issue.Key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: mustClaimToken(t, issue.Key, claim.RoleArchitect), GivenAt: time.Now().UTC()}
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for i, task := range []string{"a", "b"} {
		tasks = append(tasks, record.PlanTask{Issue: issue.Key, Generation: 1, Task: task, PlanVersion: 1, BlockText: "Do " + task + ".",
			State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: i + 1}})
		steps = append(steps,
			record.PlanStep{Issue: issue.Key, Generation: 1, Task: task, Position: 1, Role: "implementer", Type: "implementation",
				Agent: claim.Agent("implementer-" + task)},
			record.PlanStep{Issue: issue.Key, Generation: 1, Task: task, Position: 2, Role: "reviewer", Type: "review",
				Agent: claim.Agent("reviewer-" + task)})
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		open, err := records.OpenRuns(ctx, tx, []string{issue.Key})
		if err != nil {
			return err
		}
		for _, run := range open {
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		if err := records.DeletePlan(ctx, tx, issue.Key, issue.Generation); err != nil {
			return err
		}
		return records.PutPlan(ctx, tx, v, tasks, steps)
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", issue.Key, err)
	}
	st := outboxTreeStore(t, pool, issue.Key)
	roles := []claim.Role{claim.RoleImplementer, claim.RoleReviewer}
	for _, role := range roles {
		// Each worker as the idle release leaves it: suspended with the source `released`,
		// serving the issue's generation.
		if err := st.PutClaim(ctx, supervise.Claim{Token: mustClaimToken(t, issue.Key, role), Project: "legion",
			Tree: issue.Tree, Issue: issue.Key, Role: role, TreeEpoch: 1, Generation: 1, ServingGeneration: 1,
			State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased, Session: "ses-" + string(role),
			SessionFile: "/tmp/" + string(role) + ".jsonl", PluginContract: api.DaemonAPIVersion()}); err != nil {
			t.Fatalf("seed the released %s: %v", role, err)
		}
	}
	runner := &outbox{pool: pool, records: records, project: "legion", dispatchProject: "LEGION", trees: st,
		log: quietLogger(), backstop: time.Hour, now: time.Now}
	released, err := runner.issue(ctx, issue.Key)
	if err != nil {
		t.Fatalf("read %s as the teardown does: %v", issue.Key, err)
	}
	if len(released.Running) != 2 {
		t.Fatalf("%s reads the running steps %+v, want task a's and task b's: the case's premise", issue.Key, released.Running)
	}
	if err := runner.armBackstops(ctx, released); err != nil {
		t.Fatalf("arm the release's backstops: %v", err)
	}
	for _, role := range roles {
		var open int
		if err := pool.QueryRow(ctx, `select count(*) from pod_wake_backstops where issue = $1 and not fired and role = $2`,
			issue.Key, string(role)).Scan(&open); err != nil {
			t.Fatalf("count the open backstops of the %s: %v", role, err)
		}
		if open != 1 {
			t.Errorf("after the release the %s of %s has %d open backstops, want 1: the worker of each running step", role, issue.Key, open)
		}
	}
}
