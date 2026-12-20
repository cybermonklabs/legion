package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The retro case below is seeded: a passed off main beside k done is written through the store,
// because neither version shape of the first subtest can add a ready input to a retro, and the
// stale certificate is written after the retro rather than reached by a rework of a. The base-ancestry
// column is added where the base lacks it and seeded empty, so a loader that reads it
// (PassedHeadOnMain = passed_head_on_base == passed_head) reads a as not known on main, and a
// loader that does not read it reads the same.
func TestRetroMergedWithPassedInputAndStaleAttester(t *testing.T) {
	t.Parallel()
	t.Run("no plan version adds the input at retro", func(t *testing.T) {
		t.Parallel()
		pool := attestationPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Retro)
		seedKeyed(t, pool, root.Key, root.Generation,
			keyedTask{id: "m", steps: []string{"implementer:m"}, state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceRetro}})
		m := keyed(t, "m", "", []string{"implementer:m"})
		a := keyed(t, "a", "", []string{"implementer:a"})

		// register_plan refuses this before any fact (api's plan.Refusals): a would be a second sink.
		independent := plan.Plan{ArtifactID: "plan-artifact", Version: 2, Tasks: []plan.Task{m, a}}
		refused := plan.Refusals(independent, record.BuiltinDeployment)
		if !slices.ContainsFunc(refused, func(r plan.Refusal) bool { return strings.Contains(r.Reason, "no task needs") }) {
			t.Fatalf("the route's check of a version adding an independent a = %+v, want the two-sink refusal", refused)
		}

		apply := applyFactsRaw(t, pool, engine)
		needed := plan.Plan{ArtifactID: "plan-artifact", Version: 2, Tasks: []plan.Task{keyed(t, "m", "", []string{"implementer:m"}, "a"), a}}
		if refused := plan.Refusals(needed, record.BuiltinDeployment); len(refused) != 0 {
			t.Fatalf("the route's check of a version making m need a = %+v, want it passed to the engine", refused)
		}
		dependent := apply("add-need", laterVersion(t, root.Key, root.Generation, 2, needed.Tasks...))
		if dependent.Refusal == nil || !strings.Contains(dependent.Refusal.Message, "task m is running") {
			t.Fatalf("the version making the retro's m need a = %+v, want the running task's change refused", dependent.Refusal)
		}
		if _, found := tasksOf(t, pool, engine, root.Key)["a"]; found {
			t.Fatal("a refused version left task a in the plan")
		}
		mustTake(t, "the control: a version changing only m's text at its retro",
			apply("text-only", laterVersion(t, root.Key, root.Generation, 2, keyed(t, "m", " More detail.", []string{"implementer:m"}))))
	})

	for _, merged := range []bool{true, false} {
		name := "m's pull request merged during its retro"
		if !merged {
			name = "control: m's pull request still open"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRigOn(t, attestationPool(t), "")
			retroClaim := seedRetroBesideTasks(t, rig, []planTask{
				{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				{id: "k", steps: []string{"tester"}, agents: []claim.Agent{"test-k"}, needs: []string{"a"}, state: record.TaskDone, place: stepPlace(1)},
			}, []string{"k"}, record.PullRequest{State: record.PullRequestOpen, Issue: waitRoot, Repo: waitRepo, Number: 44,
				Branch: claim.IssueBranch(waitRoot) + ".a", Base: "main", HeadSHA: "head-a", Failing: []string{}})
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				ctx, store := t.Context(), record.NewStore()
				if err := store.SetJoinedHeads(ctx, tx, waitRoot, waitGeneration, "k", "head-k", map[string]string{"a": "head-a"}); err != nil {
					return err
				}
				if err := store.PutAttestation(ctx, tx, record.Attestation{Issue: waitRoot, Generation: waitGeneration, Task: "a", Attester: "k",
					Position: 1, Entry: 1, SourceHead: "head-a", ReadHead: "head-k", Verdict: "pass"}); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `alter table plan_tasks add column if not exists passed_head_on_base text not null default ''`); err != nil {
					return err
				}
				tag, err := tx.Exec(ctx, `update plan_tasks set passed_head_on_base = '' where issue = $1 and generation = $2 and task = 'a' and passed_head = 'head-a'`,
					waitRoot, int64(waitGeneration))
				if err == nil && tag.RowsAffected() != 1 {
					err = fmt.Errorf("seed a's base ancestry: %d rows, want 1", tag.RowsAffected())
				}
				return err
			})
			rig.stands(waitRoot, phase.Retro, "retro")

			if merged {
				rig.mergeRoot()
				rig.stands(waitRoot, phase.Retro, "retro")
			}
			mustTake(t, "m's retro completion", rig.fact(intake.HandoffComplete{Issue: waitRoot, Generation: waitGeneration, Task: "m",
				Role: claim.RoleImplementer, Claim: retroClaim, Summary: "retro done", Commit: headOne}))

			wantM := coreworkflow.TaskRunning
			if merged {
				rig.stands(waitRoot, phase.Verifying, "testing")
				if got := rig.issue(waitRoot).OwnState; got != record.IssueVerifying {
					t.Fatalf("the issue's own state after the retro = %q, want verifying", got)
				}
				wantM = coreworkflow.TaskVerifying
			} else {
				rig.stands(waitRoot, phase.Merging, PhaseStatus(phase.Merging))
			}
			loaded := loadedTasks(t, rig)
			if a := loaded["a"]; a.State != coreworkflow.TaskPassed || a.PullState != coreworkflow.PullRequestOpen || a.PullMergedIntoIssueBase ||
				a.PassedHeadOnMain {
				t.Fatalf("a after the retro = %+v, want passed with its own pull request open and not on main", a)
			}
			if loaded["k"].State != coreworkflow.TaskDone || loaded["m"].State != wantM {
				t.Fatalf("after the retro k = %+v, m = %+v; want k done and m %s", loaded["k"], loaded["m"], wantM)
			}

			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				return record.NewStore().PutAttestation(t.Context(), tx, record.Attestation{Issue: waitRoot, Generation: waitGeneration,
					Task: "a", Attester: "k", Position: 1, Entry: 1, SourceHead: "old-a", ReadHead: "head-k", Verdict: "pass"})
			})
			// A fact that writes only the issue's record runs the settle (held_release_test.go).
			applyInTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
				return rig.engine.store.DeleteHandover(ctx, tx, waitRoot)
			})

			loaded = loadedTasks(t, rig)
			joins := joinRowAttempts(t, rig.pool, waitRoot, "k")
			var reads int
			if err := rig.pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = 'task_branch'
				and payload->>'task' = 'a' and payload->>'readAttestations' = 'true'`, waitRoot).Scan(&reads); err != nil {
				t.Fatal(err)
			}
			t.Logf("after the stale settle: a = %+v; k = %+v; m = %+v; k's joins %v; a's queued attestation reads %d",
				loaded["a"], loaded["k"], loaded["m"], joins, reads)
			if merged {
				if k := loaded["k"]; k.State != coreworkflow.TaskDone || len(joins) != 0 {
					t.Fatalf("while m verifies, k with stale evidence = %+v, joins %v; want it left done with no rejoin", k, joins)
				}
			} else if k := loaded["k"]; k.State != coreworkflow.TaskRunning || k.Wait != coreworkflow.WaitJoin || len(joins) != 1 {
				t.Fatalf("with m still merging, k with stale evidence = %+v, joins %v; want one rejoin", k, joins)
			}
			if a := loaded["a"]; a.State != coreworkflow.TaskPassed || reads == 0 {
				t.Fatalf("a = %+v with %d queued attestation reads, want it passed with its read of its own head queued", a, reads)
			}
		})
	}

	// The adapter's contract: the issue never verifies while another task runs. j attests a and runs
	// at its tester's step when m's own pull request merges during m's retro. The retro's completion
	// takes the merge (m done at its merge), but ownStateAfter (line.go) keeps verifying only where
	// every task is done, passed or left, so moveTask writes no own state, and the issue stands where
	// j puts it. The loader reads m as done, not verifying (corerun/workflowcore/line.go state).
	t.Run("m's pull request merged during its retro while attester j runs", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRigOn(t, attestationPool(t), "")
		retroClaim := seedRetroBesideTasks(t, rig, []planTask{
			{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
			{id: "k", steps: []string{"tester"}, agents: []claim.Agent{"test-k"}, needs: []string{"a"}, state: record.TaskDone, place: stepPlace(1)},
			{id: "j", steps: []string{"tester"}, agents: []claim.Agent{"test-j"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
		}, []string{"k", "j"})
		seedRecord(t, rig.pool, func(tx pgx.Tx) error {
			ctx, store := t.Context(), record.NewStore()
			for _, attester := range []string{"k", "j"} {
				if err := store.SetJoinedHeads(ctx, tx, waitRoot, waitGeneration, attester, "head-"+attester, map[string]string{"a": "head-a"}); err != nil {
					return err
				}
			}
			return store.PutAttestation(ctx, tx, record.Attestation{Issue: waitRoot, Generation: waitGeneration, Task: "a", Attester: "k",
				Position: 1, Entry: 1, SourceHead: "head-a", ReadHead: "head-k", Verdict: "pass"})
		})

		rig.mergeRoot()
		if m := tasksOf(t, rig.pool, rig.engine, waitRoot)["m"]; m.State != record.TaskRunning || m.Place != (record.TaskPlace{Kind: record.PlaceRetro}) {
			t.Fatalf("m after its pull request merged = %s at %+v, want still running at its retro", m.State, m.Place)
		}
		mustTake(t, "m's retro completion", rig.fact(intake.HandoffComplete{Issue: waitRoot, Generation: waitGeneration, Task: "m",
			Role: claim.RoleImplementer, Claim: retroClaim, Summary: "retro done", Commit: headOne}))

		issue, tasks := rig.issue(waitRoot), tasksOf(t, rig.pool, rig.engine, waitRoot)
		t.Logf("after the retro: issue at %s (own state %q, status %q); m = %s at %+v; j = %s at %+v",
			issue.Phase, issue.OwnState, issue.Status, tasks["m"].State, tasks["m"].Place, tasks["j"].State, tasks["j"].Place)
		if issue.Phase == phase.Verifying || issue.OwnState != record.IssueStateNone {
			t.Fatalf("the issue after the retro stands at %s with own state %q while j runs, want no verifying", issue.Phase, issue.OwnState)
		}
		if issue.Phase != phase.Testing || tasks["m"].State != record.TaskDone || tasks["j"].State != record.TaskRunning {
			t.Fatalf("after the retro the issue stands at %s, m is %s and j %s; want testing, where j runs, with m done at its merge",
				issue.Phase, tasks["m"].State, tasks["j"].State)
		}
		loaded := loadedTasks(t, rig)
		if loaded["m"].State != coreworkflow.TaskDone || loaded["j"].State != coreworkflow.TaskRunning {
			t.Fatalf("loaded m = %+v, j = %+v; want m done, not verifying, and j running", loaded["m"], loaded["j"])
		}
	})
}

// loadedTasks is each task of the root as the workflow core's loader reads the committed record.
func loadedTasks(t *testing.T, rig *waitRig) map[string]coreworkflow.Task {
	t.Helper()
	tasks := map[string]coreworkflow.Task{}
	for _, task := range committedCoreState(t, rig.pool, rig.engine, waitRoot).Tasks {
		tasks[task.ID] = task
	}
	return tasks
}

// seedRetroBesideTasks seeds the root with m, an implementer needing mNeeds, running at its retro
// beside others, in a run that selects task attestation: #42 is m's own pull request, open, on the
// issue's branch, each other task has a branch of its own and one run at step 1, open where it
// runs, and prs are recorded after the branches, before any run starts. It answers the claim of
// m's retro, whose run is open: impl-m's, the agent of m's implementation step, which works the
// retro of a task with one (record.StepRunClaim), not the implementer's own claim.
func seedRetroBesideTasks(t *testing.T, rig *waitRig, others []planTask, mNeeds []string, prs ...record.PullRequest) claim.Token {
	t.Helper()
	seedIssue(t, rig.pool, record.Issue{Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot,
		Project: "LEGION", Title: "root", Phase: phase.Retro, Generation: waitGeneration, Status: "retro", DispatchStatus: "retro", Rank: "U",
		LastDispatchSeq: 1})
	seedTreeLifecycle(t, rig.pool, waitRoot)
	seedGate(t, rig.pool, record.DesignGate{Issue: waitRoot, ArtifactID: "artifact-208", LatestVersion: 4, ApprovedVersion: new(4)})
	seedPhase(t, rig.pool, record.PhaseRow{Issue: waitRoot, Role: claim.RoleMerger, Claim: "root-merger", HandoffCommit: headOne})
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: waitRoot, Repo: waitRepo, Number: waitRootNumber,
		Branch: claim.IssueBranch(waitRoot), Base: "main", HeadSHA: headOne, Failing: []string{}})
	seedTasks(t, rig.pool, waitRoot, waitGeneration, append(slices.Clone(others), planTask{id: "m", steps: []string{"implementer"},
		agents: []claim.Agent{"impl-m"}, needs: mNeeds, state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceRetro}})...)
	for _, task := range others {
		seedTaskBranch(t, rig.pool, waitRoot, task.id, claim.IssueBranch(waitRoot)+"."+task.id)
	}
	seedTaskBranch(t, rig.pool, waitRoot, "m", claim.IssueBranch(waitRoot))
	for _, pr := range prs {
		seedPR(t, rig.pool, pr)
	}
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		return record.NewStore().MarkRunStarted(t.Context(), tx, waitRoot, waitGeneration, waitRoot, waitMergedAt.Add(-time.Hour), true)
	})
	assertAttestationRun(t, rig.pool, waitRoot, waitGeneration)
	for _, task := range others {
		seedRunAt(t, rig.pool, waitRoot, waitGeneration, record.StepPlace{Task: task.id, Kind: record.PlaceStep, Place: 1},
			agentClaim(t, waitRoot, task.agents[0]), record.RunEntry{Entry: 1}, waitMergedAt.Add(-time.Hour), task.state == record.TaskRunning)
	}
	retroClaim := agentClaim(t, waitRoot, "impl-m")
	seedPhase(t, rig.pool, record.PhaseRow{Issue: waitRoot, Role: claim.RoleImplementer, Claim: retroClaim, StepTask: "m"})
	seedRunAt(t, rig.pool, waitRoot, waitGeneration, record.StepPlace{Task: "m", Kind: record.PlaceRetro}, retroClaim,
		record.RunEntry{Entry: 1}, waitMergedAt.Add(-time.Minute), true)
	return retroClaim
}
