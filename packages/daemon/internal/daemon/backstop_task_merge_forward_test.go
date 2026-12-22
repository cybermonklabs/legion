package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A release arms no backstop for the worker of a task's step that a merge forward of that task's
// pull request holds, and arms the worker of the other task's step at the same phase:
// the issue stands at step, on a plan of two tasks, a, `implementer checker`, and b, `implementer
// critic`, each at its step 2, a step of a role the deployment defines, whose agents are
// implementer-a, check-a, implementer-b and crit-b. b's pull request #45 holds the implementer's
// ask of the merge forward of its head, made at step and not landed, and a has no pull request.
// Of the released claims of check-a and crit-b, check-a owes its step and is armed, and crit-b,
// held, owes nothing and is armed none (getsBackstop, which reads the hold on the claim's own task
// as the owed route and the workflow read it: record.FillIdleClaimsAt). The rows are written
// through the record directly, so the release reads two tasks already standing at their steps.
// Task z, needing a and b and never started, is the plan's one task that no task needs, as intake
// requires (record.HoldPlanSinks); it has no pull request of its own.
//
// The fault it catches is borrowing the merging task's hold for every claim. The control is
// FillIdleClaimsAt keeping pr = merge in its found-run branch instead of selecting the task pull
// request whose Branch equals run.Branch. This plan's merging task, z, has no pull request
// (record.Store.MergePullRequest answers nil), so crit-b's hold is lost and its backstop is armed
// too.
func TestAReleaseArmsNoBackstopForTheWorkerAMergeForwardOfItsOwnTaskHolds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "root", Phase: phase.Step, Generation: 1, Status: "in_progress", Rank: "U",
		LastDispatchSeq: 1}
	v := record.PlanVersion{Issue: issue.Key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: mustClaimToken(t, issue.Key, claim.RoleArchitect), GivenAt: time.Now().UTC()}
	agents := map[string]claim.Agent{"a": "check-a", "b": "crit-b"}
	roles := map[string]claim.Role{"a": "checker", "b": "critic"}
	types := map[string]stepplan.Type{"a": stepplan.TypeTesting, "b": stepplan.TypeReview}
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for _, task := range []string{"a", "b"} {
		tasks = append(tasks, record.PlanTask{Issue: issue.Key, Generation: 1, Task: task, PlanVersion: 1, BlockText: "Do " + task + ".",
			State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}})
		steps = append(steps,
			record.PlanStep{Issue: issue.Key, Generation: 1, Task: task, Position: 1, Role: "implementer", Type: "implementation",
				Agent: claim.Agent("implementer-" + task)},
			record.PlanStep{Issue: issue.Key, Generation: 1, Task: task, Position: 2, Role: string(roles[task]), Type: types[task],
				Agent: agents[task]})
	}
	tasks = append(tasks, record.PlanTask{Issue: issue.Key, Generation: 1, Task: "z", PlanVersion: 1, BlockText: "Do z.",
		State: record.TaskWaiting, Needs: []string{"a", "b"}})
	steps = append(steps, record.PlanStep{Issue: issue.Key, Generation: 1, Task: "z", Position: 1, Role: "reviewer", Type: "review",
		Agent: "review-z"})
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
			return err
		}
		if err := seedRunningPlan(ctx, tx, records, v, tasks, steps, nil, map[string]claim.Token{
			"a": agentClaimToken(t, issue.Key, agents["a"]),
			"b": agentClaimToken(t, issue.Key, agents["b"]),
		}); err != nil {
			return err
		}
		branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, issue.Key, 1, "b"))
		if err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: issue.Key, Repo: "acme/widgets",
			Number: 45, Branch: branch, Base: "main", HeadSHA: "head-b", Failing: []string{},
			MergeForward: &record.MergeForward{Head: "head-b", Base: "main", Phase: phase.Step, Role: claim.RoleImplementer,
				Why: record.ConflictCheckNotGreen}}, record.PullRequestWritePut)

	}); err != nil {
		t.Fatalf("seed the plan and b's pull request of %s: %v", issue.Key, err)
	}
	putOutboxIssue(t, pool, records, issue)
	st := outboxTreeStore(t, pool, issue.Key)
	// Each released claim as the idle release leaves it: suspended with the source `released`,
	// serving the issue's generation.
	var want []string
	for _, task := range []string{"a", "b"} {
		token, err := claim.AgentToken("legion", issue.Key, agents[task])
		if err != nil {
			t.Fatalf("the claim of %s on %s: %v", agents[task], issue.Key, err)
		}
		if task == "a" {
			want = append(want, string(token))
		}
		if err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: roles[task],
			TreeEpoch: 1, Generation: 1, ServingGeneration: 1, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased,
			Session: "ses-" + string(token), SessionFile: "/tmp/" + string(token) + ".jsonl", PluginContract: api.DaemonAPIVersion()}); err != nil {
			t.Fatalf("seed the released claim %s: %v", token, err)
		}
	}
	runner := &outbox{pool: pool, records: records, project: "legion", dispatchProject: "LEGION", trees: st,
		log: quietLogger(), backstop: time.Hour, now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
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
	if got := openBackstopTokens(t, pool, issue.Key); !slices.Equal(got, want) {
		t.Fatalf("after the release the open backstops of %s are %q, want %q: a's check-a alone, since the merge forward of b's #45 holds b's crit-b",
			issue.Key, got, want)
	}
}
