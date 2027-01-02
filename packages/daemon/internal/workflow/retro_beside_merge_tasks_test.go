package workflow

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func parentOfTwoTasks(t *testing.T) (*pgxpool.Pool, *Engine, int64) {
	t.Helper()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Reviewing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer-2", "reviewer"}, needs: []string{"a"},
			state: record.TaskRunning, place: stepPlace(2)})
	branches := map[string]string{}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		st := record.NewStore()
		if err := st.MarkRunStarted(t.Context(), tx, root.Key, root.Generation, root.Tree, stepClock, true); err != nil {
			return err
		}
		for _, task := range []string{"b", "a"} {
			branch, err := st.AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, st, root.Key, root.Generation, task))
			if err != nil {
				return err
			}
			branches[task] = branch
		}
		return nil
	})
	if branches["a"] != "legion/LEGION-208" || branches["b"] != "legion/LEGION-208.b" {
		t.Fatalf("the tasks of LEGION-208 took the branches %v, want a on legion/LEGION-208 and b on legion/LEGION-208.b", branches)
	}
	seedPR(t, pool, record.PullRequest{State: record.PullRequestMerged, Issue: root.Key, Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208",
		HeadSHA: "head-a", MergeSHA: "merge-42", Failing: []string{}})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 45, Branch: "legion/LEGION-208.b",
		HeadSHA: "head-b", Failing: []string{}})
	stepChild(t, pool, heldParentChild, phase.Implementing, nil)
	if w := walkOf(t, pool, engine, root.Key); !w.RetroBesideMerge {
		t.Fatalf("the walk of LEGION-208 = %v, want the retro beside the merge", w.Line)
	}

	mark := lastOutboxID(t, pool)
	taskMoves(t, pool, engine, root.Key, "b", TriggerReviewApproved, "")
	return pool, engine, mark
}

func laterTaskText(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, task, text string) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		st := record.NewStore()
		stored, err := st.Plan(t.Context(), tx, key, generation)
		if err != nil {
			return err
		}
		v := stored.Version
		v.Version = 2
		var steps []record.PlanStep
		for i := range stored.Tasks {
			stored.Tasks[i].PlanVersion = v.Version
			if stored.Tasks[i].Task == task {
				stored.Tasks[i].BlockText = text
			}
			steps = append(steps, stored.Steps[stored.Tasks[i].Task]...)
		}
		return st.PutPlan(t.Context(), tx, v, stored.Tasks, steps)
	})
}

func TestTheMoveOfAParentOfTwoTasksIntoMergingNamesTheMergingTasksPullRequest(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool, engine, mark := parentOfTwoTasks(t)

	issueStandsIn(t, pool, key, phase.Merging)
	assertTask(t, tasksOf(t, pool, engine, key), "b", record.TaskRunning, record.TaskPlace{Kind: record.PlaceMerge})
	supervises := supervisesSince(t, pool, key, mark)
	mergers := phaseStartsOf(supervises, phase.Merging)
	if len(mergers) != 1 || mergers[0].Role != claim.RoleMerger || mergers[0].PlanTask != "b" {
		t.Fatalf("starts of %s's merge at the move = %+v, want the merger's one, of task b", key, mergers)
	}
	if want := pullRequestLabel + ": sjawhar/legion#45."; !strings.Contains(mergers[0].Task, want) || strings.Contains(mergers[0].Task, "#42") {
		t.Fatalf("the merger's task = %q, want it to name b's pull request (%q) and not a's #42", mergers[0].Task, want)
	}
	retros := retroStartsOf(supervises)
	if len(retros) != 1 || !strings.Contains(retros[0].Task, pullRequestLabel+": sjawhar/legion#45.") || strings.Contains(retros[0].Task, "#42") {
		t.Fatalf("starts of %s's retro at the move = %+v, want one naming b's pull request #45 and not a's #42", key, retros)
	}
}

func TestTheRetroBesideTheMergeOfTwoTasksIsTheMergingTasks(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool, engine, mark := parentOfTwoTasks(t)

	retros := retroStartsOf(supervisesSince(t, pool, key, mark))
	if len(retros) != 1 || retros[0].PlanTask != "b" || retros[0].Branch != "legion/LEGION-208.b" {
		t.Fatalf("starts of %s's retro at the move = %+v, want one naming plan task b and its branch legion/LEGION-208.b", key, retros)
	}
	retro := retros[0]
	if !strings.Contains(retro.Task, "Do b.") || strings.Contains(retro.Task, "Do a.") {
		t.Fatalf("the retro's task = %q, want it composed with b's text and not a's", retro.Task)
	}

	const later = "Do b, and its manual."
	laterTaskText(t, pool, key, 1, "b", later)
	var sent string
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := engine.store.Plan(ctx, tx, key, retro.RetroRun)
		if err != nil {
			return err
		}
		sent = SentTask(retro.Task, retro.PlanTask, stored)
		return nil
	})
	if !strings.Contains(sent, later) || strings.Contains(sent, "Do b.\n") || strings.Contains(sent, "Do a.") {
		t.Fatalf("the retro's task at its send = %q, want b's later text %q in place of %q, and no word of a", sent, later, "Do b.")
	}
}

func twoMergingRetros(t *testing.T) (*retroRig, record.Issue, int64, func()) {
	t.Helper()
	r := newRetroRig(t)
	root := stepRoot(t, r.pool, phase.Merging)
	key := root.Key
	merge := record.TaskPlace{Kind: record.PlaceMerge}
	seedTasks(t, r.pool, key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: merge},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskRunning, place: merge})
	seedRecord(t, r.pool, func(tx pgx.Tx) error {
		return r.engine.store.MarkRunStarted(t.Context(), tx, key, root.Generation, root.Tree, r.engine.now(), true)
	})
	seedTaskBranch(t, r.pool, key, "a", claim.IssueBranch(key))
	seedTaskBranch(t, r.pool, key, "b", claim.IssueBranch(key)+".b")
	a := record.PullRequest{Issue: key, Repo: root.GitHubRepo, Number: 42, State: record.PullRequestOpen,
		Branch: claim.IssueBranch(key), HeadSHA: "head-a", Base: "main", Failing: []string{}}
	b := record.PullRequest{Issue: key, Repo: root.GitHubRepo, Number: 45, State: record.PullRequestOpen,
		Branch: claim.IssueBranch(key) + ".b", HeadSHA: "head-b", Base: "main", Failing: []string{}}
	seedPR(t, r.pool, a)
	seedPR(t, r.pool, b)
	give := func(task string, pr *record.PullRequest) {
		t.Helper()
		factTx(t, r.pool, r.engine, func(ctx context.Context, tx pgx.Tx) error {
			scope, err := r.engine.scopeOf(ctx, tx, root, task)
			if err != nil {
				return err
			}
			return r.engine.giveRetroBesideMerge(ctx, tx, scope, pr, false)
		})
	}
	mark := lastOutboxID(t, r.pool)
	give("a", &a)
	r.at(time.Minute)
	give("b", &b)
	return r, root, mark, func() { give("b", &b) }
}

func retroOfTaskNow(t *testing.T, r *retroRig, key string, generation uint64, task string) *record.RunRetro {
	t.Helper()
	var retro *record.RunRetro
	factTx(t, r.pool, r.engine, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		retro, err = r.engine.store.RetroOfTask(ctx, tx, record.TaskRetroKey{Issue: key, Generation: generation, Task: task})
		return err
	})
	return retro
}

func retroAtTheMerge(t *testing.T) (*retroRig, record.Issue) {
	t.Helper()
	r := newRetroRig(t)
	root := stepRoot(t, r.pool, phase.Merging)
	key := root.Key
	seedTasks(t, r.pool, key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning,
			place: record.TaskPlace{Kind: record.PlaceMerge}})
	seedRecord(t, r.pool, func(tx pgx.Tx) error {
		return r.engine.store.MarkRunStarted(t.Context(), tx, key, root.Generation, root.Tree, r.engine.now(), true)
	})
	seedTaskBranch(t, r.pool, key, "a", claim.IssueBranch(key))
	pr := record.PullRequest{Issue: key, Repo: root.GitHubRepo, Number: 42, State: record.PullRequestOpen,
		Branch: claim.IssueBranch(key), HeadSHA: headOne, Base: "main", Failing: []string{}}
	seedPR(t, r.pool, pr)
	factTx(t, r.pool, r.engine, func(ctx context.Context, tx pgx.Tx) error {
		scope, err := r.engine.scopeOf(ctx, tx, root, "a")
		if err != nil {
			return err
		}
		return r.engine.giveRetroBesideMerge(ctx, tx, scope, &pr, false)
	})
	issueStandsIn(t, r.pool, key, phase.Merging)
	if row, found := runRetroOf(t, r.pool, key, root.Generation); !found || !row.open() {
		t.Fatalf("the run_retros row of %s in merging = %+v (found %t), want the retro beside the merge open", key, row, found)
	}
	return r, root
}

func TestAFailedClaimEndsOnlyItsOwnTasksRetro(t *testing.T) {
	t.Parallel()
	r, root, mark, _ := twoMergingRetros(t)
	key := root.Key
	if bounds := rowsSince(t, r.pool, key, "retro_bound", mark); len(bounds) != 0 {
		t.Fatalf("queued retro bounds = %d; want none: no clock ends a retro", len(bounds))
	}
	failed := func(agent claim.Agent) intake.ClaimFailed {
		return intake.ClaimFailed{Issue: key, Role: claim.RoleImplementer, Claim: agentClaim(t, key, agent),
			Reason: "the pod ended", Cause: supervise.CauseDied}
	}

	r.at(25 * time.Hour)
	if _, ends, _ := retroStepsSince(t, r.pool, key, mark); len(ends) != 0 {
		t.Fatalf("a day after the retros opened, ends %+v; want both retros still open", ends)
	}
	mustTake(t, "a's agent's failed claim", r.apply("a-failed", failed("implementer")))
	_, ends, ratings := retroStepsSince(t, r.pool, key, mark)
	if len(ends) != 1 || ends[0].Task != "a" || ends[0].Result == nil || *ends[0].Result != string(ResultStopped) || len(ratings) != 0 {
		t.Fatalf("a's agent's failed claim published ends %+v and ratings %+v; want only a stopped", ends, ratings)
	}
	if retro := retroOfTaskNow(t, r, key, root.Generation, "a"); retro == nil || retro.Open() || retro.EndedBy != record.RetroEndAgentGone {
		t.Fatalf("a's retro after its agent's failed claim = %+v; want it ended with its agent gone", retro)
	}

	r.at(25*time.Hour + time.Minute)
	mustTake(t, "a's agent's failed claim again", r.apply("a-failed-again", failed("implementer")))
	if _, replayEnds, _ := retroStepsSince(t, r.pool, key, mark); len(replayEnds) != 1 {
		t.Fatalf("a's agent's second failed claim ended another retro: %+v", replayEnds)
	}
	mustTake(t, "b's agent's failed claim", r.apply("b-failed", failed("implementer-2")))
	_, ends, ratings = retroStepsSince(t, r.pool, key, mark)
	if len(ends) != 2 || ends[1].Task != "b" || ends[1].Result == nil || *ends[1].Result != string(ResultStopped) || len(ratings) != 0 {
		t.Fatalf("after both failed claims, ends %+v and ratings %+v; want b stopped after a with no rating", ends, ratings)
	}
	issueStandsIn(t, r.pool, key, phase.Merging)
	// The claims work only the retros beside the merge, so their failures lose no step of the issue: no WorkerLost, whose
	// worker-died notice follows each one the engine requests.
	if died := noticesOfKind(t, r.pool, key, "worker-died"); len(died) != 0 {
		t.Fatalf("the failed claims of the retros beside the merge told the worker-died notices %+v; want none", died)
	}
}
