package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan" // the package's own `plan` type holds the bare name
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The daemon answers supervise's Deps.PhaseHolds with the plan task a delivery names
// (supervise.Delivery.PlanTask): a merger's task for task a, held at its merge, is no work of
// LEGION-208 though task b runs at its merge in the same phase, and the same task for task b is.
// A plan of two tasks cannot be registered in this release, so the rows are written through the
// record directly.
//
// The fault it catches is the daemon's read passing no plan task (record.PhaseHolds with ""), under
// which a held task's queued merge is sent while another task stands the issue in merging (its
// control: phaseHolds asking record.PhaseHolds with "", under which task a's delivery holds).
func TestPhaseHoldsDropsAHeldTasksDeliveryBesideAnotherTasksAct(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "root", Phase: phase.Merging, Generation: 1, Status: "in_progress", Rank: "U",
		LastDispatchSeq: 1}
	putOutboxIssue(t, pool, records, issue)
	v := record.PlanVersion{Issue: issue.Key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: mustClaimToken(t, issue.Key, claim.RoleArchitect), GivenAt: time.Now().UTC()}
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for _, task := range []struct {
		id    string
		state record.TaskState
	}{{"a", record.TaskHeld}, {"b", record.TaskRunning}} {
		tasks = append(tasks, record.PlanTask{Issue: issue.Key, Generation: 1, Task: task.id, PlanVersion: 1, BlockText: "Do " + task.id + ".",
			Merges: true, State: task.state, Place: record.TaskPlace{Kind: record.PlaceMerge}})
		steps = append(steps, record.PlanStep{Issue: issue.Key, Generation: 1, Task: task.id, Position: 1, Role: "implementer",
			Type: "implementation", Agent: claim.Agent("implementer-" + task.id)})
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPlan(ctx, tx, v, tasks, steps)
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", issue.Key, err)
	}
	holds := (&workflowRuntime{pool: pool, records: records}).phaseHolds
	for _, tc := range []struct {
		task string
		want bool
	}{{"a", false}, {"b", true}} {
		got, err := holds(ctx, supervise.Claim{Issue: issue.Key, Role: claim.RoleMerger},
			supervise.Delivery{Phase: phase.Merging, Generation: 1, PlanTask: tc.task})
		if err != nil {
			t.Fatalf("phaseHolds for task %s: %v", tc.task, err)
		}
		if got != tc.want {
			t.Fatalf("phaseHolds of the merger's task for task %s, held %v, beside the other task's merge = %v, want %v",
				tc.task, tc.task == "a", got, tc.want)
		}
	}
}

// planTaskSeed is one task of a plan the daemon's tests write through the record, since a plan of
// several tasks cannot be registered in this release: its id, its state, its place, and the role
// of each of its steps in order, `role` or `role:key`, each step's agent named after its role and
// its task (a step of the key owner names none). Every task merges.
type planTaskSeed struct {
	id    string
	state record.TaskState
	place record.TaskPlace
	steps []string
}

// seedPlanTasks writes version 1 of the owner's plan of issue at its generation, holding tasks.
func seedPlanTasks(t *testing.T, pool *store.Pool, records record.Store, issue record.Issue, tasks ...planTaskSeed) {
	t.Helper()
	roles := stepplan.BuiltinRoles()
	v := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: mustClaimToken(t, issue.Key, claim.RoleArchitect), GivenAt: time.Now().UTC()}
	var rows []record.PlanTask
	var steps []record.PlanStep
	for _, task := range tasks {
		rows = append(rows, record.PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: task.id, PlanVersion: 1,
			BlockText: "Do " + task.id + ".", Merges: true, State: task.state, Place: task.place})
		for i, word := range task.steps {
			role, key, _ := strings.Cut(word, ":")
			step := record.PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: task.id, Position: i + 1, Role: role, AgentKey: key,
				Type: roles[role].Type}
			if key != "owner" {
				step.Agent = claim.Agent(role + "-" + task.id)
			}
			steps = append(steps, step)
		}
	}
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPlan(ctx, tx, v, rows, steps)
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", issue.Key, err)
	}
}

// The daemon's answer to supervise's Deps.PhaseHolds judges a delivery that names its plan task by
// that task's own standing (record.PhaseHolds): task a, stopped at its merge beside task b's merge,
// runs no step, so a merger's task for a is no work of LEGION-208 though b stands it in merging;
// b's task holds, and a task naming no task holds on the phase the issue stands in. The open retro
// after the close of run 1, running at the close (record.RunRetro with its Entry set), keeps a task
// of that run's retro phase on the claim of that retro's agent alone (RunRetro.Agent): the same
// task on another claim is no work of the closed issue, whatever its plan task.
//
// The faults it catches are the daemon's read judging a named task on the issue's standing (its
// control: record.PhaseHolds refusing a named task only where it finds that task's own running step
// held, and else answering on the issue's standing, under which a's task, which runs no step, holds
// beside b's merge) and the retro after the close kept for every claim (its control: phaseHolds
// keeping the retro phase's task of that open retro whatever claim it is on, RunRetro.Agent unread,
// under which the other claim's retro task holds).
func TestPhaseHoldsJudgesAStoppedTasksMergeAndKeepsAClosedRunsRetroForItsAgentAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("a stopped at its merge beside b at its merge", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: "LEGION-208", Title: "root", Phase: phase.Merging, Generation: 1, Status: "in_progress", Rank: "U",
			LastDispatchSeq: 1}
		putOutboxIssue(t, pool, records, issue)
		atMerge := record.TaskPlace{Kind: record.PlaceMerge}
		seedPlanTasks(t, pool, records, issue,
			planTaskSeed{id: "a", state: record.TaskStopped, place: atMerge, steps: []string{"implementer"}},
			planTaskSeed{id: "b", state: record.TaskRunning, place: atMerge, steps: []string{"implementer"}})
		holds := (&workflowRuntime{pool: pool, records: records}).phaseHolds
		for _, tc := range []struct {
			task string
			want bool
		}{{"a", false}, {"b", true}, {"", true}} {
			got, err := holds(ctx, supervise.Claim{Issue: issue.Key, Role: claim.RoleMerger},
				supervise.Delivery{Phase: phase.Merging, Generation: 1, PlanTask: tc.task})
			if err != nil {
				t.Fatalf("phaseHolds for task %q: %v", tc.task, err)
			}
			if got != tc.want {
				t.Fatalf("phaseHolds of the merger's task for task %q, a stopped at its merge beside b's = %v, want %v", tc.task, got, tc.want)
			}
		}
	})
	t.Run("the retro after the close of run 1, open on its agent's claim", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: "LEGION-208", Title: "root", Phase: phase.Done, Generation: 1, Status: "done", Rank: "U",
			LastDispatchSeq: 1}
		putOutboxIssue(t, pool, records, issue)
		agent := mustClaimToken(t, issue.Key, claim.RoleImplementer)
		started := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := records.MarkRunStarted(ctx, tx, issue.Key, 1, issue.Tree, started); err != nil {
				return err
			}
			if err := records.MarkRetroStarted(ctx, tx, issue.Key, 1, issue.Tree, started); err != nil {
				return err
			}
			return records.OpenRetroAfterClose(ctx, tx, issue.Key, 1, issue.Tree, started.Add(time.Minute), started.Add(24*time.Hour), agent, 3)
		}); err != nil {
			t.Fatalf("open the retro after the close of %s: %v", issue.Key, err)
		}
		holds := (&workflowRuntime{pool: pool, records: records}).phaseHolds
		for _, tc := range []struct {
			name  string
			token claim.Token
			task  string
			want  bool
		}{
			{"the retro's own claim, its task naming the task that merges", agent, "a", true},
			{"the retro's own claim, its task naming no task", agent, "", true},
			{"another claim, its task naming the task that merges", mustClaimToken(t, issue.Key, claim.RoleTester), "a", false},
			{"another claim, its task naming another task", mustClaimToken(t, issue.Key, claim.RoleTester), "b", false},
		} {
			got, err := holds(ctx, supervise.Claim{Token: tc.token, Issue: issue.Key, Role: claim.RoleImplementer},
				supervise.Delivery{Phase: phase.Retro, Generation: 1, PlanTask: tc.task})
			if err != nil {
				t.Fatalf("phaseHolds of %s: %v", tc.name, err)
			}
			if got != tc.want {
				t.Fatalf("phaseHolds of a retro task of run 1 on %s, the retro after the close open with its entry = %v, want %v", tc.name, got, tc.want)
			}
		}
	})
}
