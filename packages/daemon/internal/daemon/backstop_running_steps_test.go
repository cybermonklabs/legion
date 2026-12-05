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
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A release arms a backstop for the released worker of each running step of its issue
// (outbox.armBackstops over workflow.OpenWorkers, getsBackstop): LEGION-208, in implementing with
// task a at the implementer's step and task b at the reviewer's, on a plan of two tasks whose
// agents are implementer-a, reviewer-a, implementer-b and reviewer-b. Claims go by task, so the
// worker of a's step is the claim of implementer-a and the worker of b's step the claim of
// reviewer-b (record.StepWorkerClaim): each is armed once, and the implementer's and the
// reviewer's own claims, released beside them, work no step and are armed none. A plan of two
// tasks cannot be registered in this release, so the rows are written through the record
// directly; the arming reads no walk.
//
// The faults it catches are an arming that reaches the first running step alone (its control: the
// loop over the first open worker only) and a worker read from its role's phases row where claims
// go by task (its control: workedStep's `token, byAgent, err := record.StepWorkerClaim(c.Project,
// c.Issue, step, rows)` written `byAgent := false; token, err := record.WorkerClaim(c.Project,
// c.Issue, c.Role, rows)`, under which the roles' own claims are armed and the agents' are not).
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
		return records.PutPlan(ctx, tx, v, tasks, steps)
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", issue.Key, err)
	}
	st := outboxTreeStore(t, pool, issue.Key)
	// Each released claim as the idle release leaves it: suspended with the source `released`,
	// serving the issue's generation.
	agents := map[claim.Role]claim.Agent{claim.RoleImplementer: "implementer-a", claim.RoleReviewer: "reviewer-b"}
	var want []string
	for role, agent := range agents {
		token, err := claim.AgentToken("legion", issue.Key, agent)
		if err != nil {
			t.Fatalf("the claim of %s on %s: %v", agent, issue.Key, err)
		}
		want = append(want, string(token))
		for _, released := range []claim.Token{token, mustClaimToken(t, issue.Key, role)} {
			if err := st.PutClaim(ctx, supervise.Claim{Token: released, Project: "legion",
				Tree: issue.Tree, Issue: issue.Key, Role: role, TreeEpoch: 1, Generation: 1, ServingGeneration: 1,
				State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased, Session: "ses-" + string(released),
				SessionFile: "/tmp/" + string(released) + ".jsonl", PluginContract: api.DaemonAPIVersion()}); err != nil {
				t.Fatalf("seed the released claim %s: %v", released, err)
			}
		}
	}
	slices.Sort(want)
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
	if got := openBackstopTokens(t, pool, issue.Key); !slices.Equal(got, want) {
		t.Fatalf("after the release the open backstops of %s are %q, want %q: the claim of the agent of each running step, once, and no role's own claim",
			issue.Key, got, want)
	}
}
