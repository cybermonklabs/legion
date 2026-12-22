package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// heldParentOfTwoTasks seeds LEGION-208, a parent whose plan holds two tasks, on the line of the
// retro beside the merge, which its run's row of run_retros records (MarkRunStarted, as its start
// writes it for a run of this release): task a, `implementer`, done at its step on the issue's own
// branch legion/LEGION-208, whose pull request #42 merged; and task b, `implementer reviewer`,
// which needs a and so is the task that merges, at its review on its own branch
// legion/LEGION-208.b, whose pull request #45 is open. heldParentChild is in implementing beneath
// it. b's review is approved, which holds the parent from merging for its children
// (holdBeforeRetro), and the child's done releases it (StartHeldRetro). It answers the store, the
// engine and the outbox mark taken before the release.
func heldParentOfTwoTasks(t *testing.T) (*pgxpool.Pool, *Engine, int64) {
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

	taskMoves(t, pool, engine, root.Key, "b", TriggerReviewApproved, "")
	held := issueOf(t, pool, engine, root.Key)
	if held.Phase != phase.Held || held.Hold == nil || held.Hold.From != phase.Merging || held.Hold.Reason != record.HoldForChildren {
		t.Fatalf("LEGION-208 after b's approval stands in %s with hold %+v, want held from merging for its children", held.Phase, held.Hold)
	}
	mark := lastOutboxID(t, pool)
	childLeavesDone(t, pool, engine)
	return pool, engine, mark
}

// laterTaskText writes version 2 of the plan of key at generation, which gives task the text text
// and keeps every other task, its steps and where each stands as the store holds them (PutPlan).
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

// The release of a parent held for its children on a plan of two tasks (heldParentOfTwoTasks)
// reads the pull request of the task that merges, b's #45, and not the pull request on the issue's
// own branch, task a's #42, which merged: the parent moves into merging with b at its merge, the
// merger's start names #45 and b's plan task, and the retro beside it names #45 too. The merge a
// move into merging finds made (record.MergedInMerging, the workflow core's take) is b's, which is
// open, so the merger starts and nothing closes.
//
// The fault it catches is the release reading the pull request on the issue's own branch, which on
// a plan of several tasks is another task's (its control: a's merged #42 starts no merger, and the
// release closes the issue on a's merge).
func TestTheReleaseOfAHeldParentOfTwoTasksNamesTheMergingTasksPullRequest(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool, engine, mark := heldParentOfTwoTasks(t)

	issueStandsIn(t, pool, key, phase.Merging)
	assertTask(t, tasksOf(t, pool, engine, key), "b", record.TaskRunning, record.TaskPlace{Kind: record.PlaceMerge})
	supervises := supervisesSince(t, pool, key, mark)
	mergers := phaseStartsOf(supervises, phase.Merging)
	if len(mergers) != 1 || mergers[0].Role != claim.RoleMerger || mergers[0].PlanTask != "b" {
		t.Fatalf("starts of %s's merge at the release = %+v, want the merger's one, of task b", key, mergers)
	}
	if want := pullRequestLabel + ": sjawhar/legion#45."; !strings.Contains(mergers[0].Task, want) || strings.Contains(mergers[0].Task, "#42") {
		t.Fatalf("the merger's task = %q, want it to name b's pull request (%q) and not a's #42", mergers[0].Task, want)
	}
	retros := retroStartsOf(supervises)
	if len(retros) != 1 || !strings.Contains(retros[0].Task, pullRequestLabel+": sjawhar/legion#45.") || strings.Contains(retros[0].Task, "#42") {
		t.Fatalf("starts of %s's retro at the release = %+v, want one naming b's pull request #45 and not a's #42", key, retros)
	}
}

// The retro beside the merge of a run whose plan holds two tasks (heldParentOfTwoTasks) is the
// retro of the task that merges: its start names b's plan task and b's own branch
// legion/LEGION-208.b, as the merger's start beside it does, and its text's working copy line
// names b's working copy (rs.walk.Branch). The retro is a task of no phase, so the start's branch
// is the branch its delivery says it works on (supervise.Delivery.BranchOf). A later version that
// gives b another text reaches the retro at
// its send: the send reads the plan of the retro's run and rewrites the retro's owner's part with
// the text in force of the task its start names (the daemon's taskText and withTextInForce,
// SentTask), and a's text stays out of it.
//
// The fault it catches is a retro start that names no plan task and no branch, which on a plan of
// several tasks names the issue's own branch, another task's, as the branch its delivery works on,
// and whose send names no task, so SentTask answers it as it was composed (its control:
// handRetroTask queues the start with neither, and the start names neither, and the send carries
// "Do b." still).
func TestTheRetroBesideTheMergeOfTwoTasksIsTheMergingTasks(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool, engine, mark := heldParentOfTwoTasks(t)

	retros := retroStartsOf(supervisesSince(t, pool, key, mark))
	if len(retros) != 1 || retros[0].PlanTask != "b" || retros[0].Branch != "legion/LEGION-208.b" {
		t.Fatalf("starts of %s's retro at the release = %+v, want one naming plan task b and its branch legion/LEGION-208.b", key, retros)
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

// Each task that merges keeps one retro beside its merge through a merge retry: a and b each open
// their own retro, on their own claim and pull request; a's merger returns a after GitHub refused
// the merge, which keeps a's retro open for its report (the core's request_backward_move, S6), so
// a's one start stays queued and its record is not ended; a passes again and its merger starts
// anew, with no second retro. The carry to a next generation keeps each task's first start.
func TestEachMergingTaskKeepsOneRetroThroughMergeRetry(t *testing.T) {
	t.Parallel()
	r := newRetroRig(t)
	root := stepRoot(t, r.pool, phase.Merging)
	key, generation := root.Key, root.Generation
	merge := record.TaskPlace{Kind: record.PlaceMerge}
	steps := []string{"implementer", "reviewer", "acceptance:owner"}
	seedTasks(t, r.pool, key, generation,
		planTask{id: "a", needs: []string{"b"}, steps: steps, agents: []claim.Agent{"implementer", "reviewer", ""}, state: record.TaskRunning, place: merge},
		planTask{id: "b", steps: steps, agents: []claim.Agent{"implementer-2", "reviewer-2", ""}, state: record.TaskDone, place: merge})
	seedRecord(t, r.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `update plan_tasks set merges = true where issue = $1 and generation = $2 and task = 'b'`, key, int64(generation)); err != nil {
			return err
		}
		return r.engine.store.MarkRunStarted(t.Context(), tx, key, generation, root.Tree, r.engine.now(), true)
	})
	branchA, branchB := claim.IssueBranch(key), claim.IssueBranch(key)+".b"
	seedTaskBranch(t, r.pool, key, "a", branchA)
	seedTaskBranch(t, r.pool, key, "b", branchB)
	prA := record.PullRequest{Issue: key, Repo: root.GitHubRepo, Number: 42, Branch: branchA, HeadSHA: headOne, Base: "main",
		State: record.PullRequestOpen, Failing: []string{}}
	prB := record.PullRequest{Issue: key, Repo: root.GitHubRepo, Number: 45, Branch: branchB, HeadSHA: "head-b", Base: "main",
		State: record.PullRequestMerged, MergeSHA: "merge-b", Failing: []string{}}
	seedPR(t, r.pool, prA)
	seedPR(t, r.pool, prB)

	// Supply the merge decisions directly so the old singleton merge gate cannot mask the
	// retro regression. B's merge was already made; it owes no merger run.
	openRetro := func(task string, pr *record.PullRequest) {
		t.Helper()
		factTx(t, r.pool, r.engine, func(ctx context.Context, tx pgx.Tx) error {
			issue, err := r.engine.store.Issue(ctx, tx, key)
			if err != nil {
				return err
			}
			if issue == nil {
				return fmt.Errorf("the retro fixture holds no issue %s", key)
			}
			s, err := r.engine.scopeOf(ctx, tx, *issue, task)
			if err != nil {
				return err
			}
			return r.engine.giveRetroBesideMerge(ctx, tx, s, pr, record.IssueMerged(pr))
		})
	}
	mark := lastOutboxID(t, r.pool)
	startA := r.engine.now()
	openRetro("a", &prA)
	r.at(time.Minute)
	startB := r.engine.now()
	openRetro("b", &prB)
	starts := supervisesSince(t, r.pool, key, mark)
	retros := retroStartsOf(starts)
	if len(retros) != 2 || retros[0].PlanTask != "a" || retros[1].PlanTask != "b" {
		t.Fatalf("retro starts for the two merging tasks = %+v, want one for a and one for b in generation %d", retros, generation)
	}
	pulls := []record.PullRequest{prA, prB}
	for i, pr := range pulls {
		branch := pr.Branch
		if branch == claim.IssueBranch(key) {
			branch = ""
		}
		wantPull := fmt.Sprintf("%s: %s#%d.", pullRequestLabel, pr.Repo, pr.Number)
		sibling := pulls[1-i]
		other := fmt.Sprintf("%s: %s#%d.", pullRequestLabel, sibling.Repo, sibling.Number)
		if retro := retros[i]; retro.RetroRun != generation || retro.Branch != branch ||
			!strings.Contains(retro.Task, wantPull) || strings.Contains(retro.Task, other) {
			t.Fatalf("task %s's retro = %+v, want its branch %q and only its own pull request %s", retro.PlanTask, retro, pr.Branch, wantPull)
		}
	}
	mergerMark := lastOutboxID(t, r.pool)
	onTask(t, r.pool, r.engine, key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return r.engine.startMove(ctx, tx, s, &prA, moveStart{into: phase.Merging, role: claim.RoleMerger, pull: decidedPull(&prA)})
	})
	first := supervisesSince(t, r.pool, key, mergerMark)
	if mergers := phaseStartsOf(first, phase.Merging); len(mergers) != 1 || mergers[0].PlanTask != "a" || mergers[0].Role != claim.RoleMerger {
		t.Fatalf("merger starts = %+v, want a's first attempt only", mergers)
	}

	r.at(2 * time.Minute)
	mustTake(t, "a's merger returning after GitHub refused the merge", r.apply("a-merge-refused", intake.BackwardMove{
		Issue: key, Requester: claim.RoleMerger, Task: "a", To: phase.Implementing, Reason: "GitHub refused the merge"}))
	assertTask(t, tasksOf(t, r.pool, r.engine, key), "a", record.TaskRunning, stepPlace(1))
	assertTask(t, tasksOf(t, r.pool, r.engine, key), "b", record.TaskDone, merge)
	// The merger's move back through the core keeps a's retro open for its report (S6), so its one
	// start stays queued beside b's, and no move ends either retro.
	if pending := retroStartsOf(supervisesSince(t, r.pool, key, mark)); len(pending) != 2 || pending[0].PlanTask != "a" || pending[1].PlanTask != "b" {
		t.Fatalf("queued retro starts after a returned = %+v, want a's and b's, each kept", pending)
	}

	taskMoves(t, r.pool, r.engine, key, "a", TriggerImplementationReady, "")
	taskMoves(t, r.pool, r.engine, key, "a", TriggerReviewApproved, "")
	assertTask(t, tasksOf(t, r.pool, r.engine, key), "a", record.TaskRunning, stepPlace(3))
	retry := lastOutboxID(t, r.pool)
	r.at(3 * time.Minute)
	signOff := rootsSignOff(t, r.pool, r.engine, key)
	signOff.Task = "a"
	mustTake(t, "the owner's second acceptance of a", r.apply("a-approved-again", signOff))
	assertTask(t, tasksOf(t, r.pool, r.engine, key), "a", record.TaskRunning, merge)
	again := supervisesSince(t, r.pool, key, retry)
	if mergers := phaseStartsOf(again, phase.Merging); len(mergers) != 1 || mergers[0].PlanTask != "a" || mergers[0].Role != claim.RoleMerger {
		t.Fatalf("merger starts after a passed again = %+v, want a new merger start for a only", mergers)
	}
	if restarted := retroStartsOf(again); len(restarted) != 0 {
		t.Fatalf("a's merge retry started another retro: %+v", restarted)
	}

	type retroFact struct {
		task, agent, outcome, endedBy string
		started                       time.Time
		open                          bool
	}
	retroFacts := func(gen uint64) []retroFact {
		t.Helper()
		rows, err := r.pool.Query(t.Context(), `select task, agent, outcome, ended_by, retro_started_at,
			opened_at is not null and ended_at is null from task_retros where issue = $1 and generation = $2 order by task`, key, int64(gen))
		if err != nil {
			t.Fatal(err)
		}
		facts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (retroFact, error) {
			var f retroFact
			err := row.Scan(&f.task, &f.agent, &f.outcome, &f.endedBy, &f.started, &f.open)
			f.started = f.started.UTC()
			return f, err
		})
		if err != nil {
			t.Fatal(err)
		}
		return facts
	}
	want := []retroFact{
		{task: "a", agent: string(agentClaim(t, key, "implementer")), started: startA, open: true},
		{task: "b", agent: string(agentClaim(t, key, "implementer-2")), started: startB, open: true},
	}
	if got := retroFacts(generation); !slices.Equal(got, want) {
		t.Fatalf("retro records after a's retry = %+v, want %+v: a's retro stays open through its merger's return and its retry, and b's is open", got, want)
	}
	for i, pr := range pulls {
		var total, own int
		err := r.pool.QueryRow(t.Context(), `select count(*),
			count(*) filter (where claim = $4 and branch = $5 and pr_repo = $6 and pr_number = $7)
			from step_starts where issue = $1 and generation = $2 and task = $3 and kind = 'retro'`,
			key, int64(generation), want[i].task, want[i].agent, pr.Branch, pr.Repo, pr.Number).Scan(&total, &own)
		if err != nil {
			t.Fatal(err)
		}
		if total != 1 || own != 1 {
			t.Errorf("task %s has %d retro step runs, %d on its own claim and pull request; want 1 of each", want[i].task, total, own)
		}
	}

	carried := generation + 1
	seedRecord(t, r.pool, func(tx pgx.Tx) error {
		return r.engine.store.CarryRunRetro(t.Context(), tx, key, generation, carried, key)
	})
	if got := retroFacts(carried); !slices.Equal(got, []retroFact{{task: "a", started: startA}, {task: "b", started: startB}}) {
		t.Errorf("carried retros = %+v, want each task's own first start without carrying either delivery or end", got)
	}
	if got := retroFacts(generation); !slices.Equal(got, want) {
		t.Errorf("carrying the run changed the original retros to %+v, want %+v", got, want)
	}
}

// A retro worker whose agent holds the retros of two tasks of the generation (their implementers
// share one agent key) may report a defect: its retro is the one its claim serves (ReviewSMFinal's
// item 12), not the one retro row of its agent, which two rows leave unanswered. Tasks a and b each
// merge by themselves with the agent "implementer", each opens its retro beside its merge, and the
// claim serves b's: the defect is recorded. The control is a claim serving a retro of neither task,
// whose defect is refused DEFECT_CALLER_NOT_ALLOWED.
func TestARetroWorkerOfTwoTasksWithOneAgentReportsADefectOfTheRetroItServes(t *testing.T) {
	t.Parallel()
	for _, serves := range []string{"b", "c"} {
		t.Run("the claim serves task "+serves, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			root := stepRoot(t, r.pool, phase.Merging)
			key, generation := root.Key, root.Generation
			merge := record.TaskPlace{Kind: record.PlaceMerge}
			steps := []string{"implementer", "reviewer", "acceptance:owner"}
			seedTasks(t, r.pool, key, generation,
				planTask{id: "a", steps: steps, agents: []claim.Agent{"implementer", "reviewer", ""}, state: record.TaskRunning, place: merge},
				planTask{id: "b", steps: steps, agents: []claim.Agent{"implementer", "reviewer", ""}, state: record.TaskRunning, place: merge})
			seedRecord(t, r.pool, func(tx pgx.Tx) error {
				return r.engine.store.MarkRunStarted(t.Context(), tx, key, generation, root.Tree, r.engine.now(), true)
			})
			branchA, branchB := claim.IssueBranch(key)+".a", claim.IssueBranch(key)+".b"
			seedTaskBranch(t, r.pool, key, "a", branchA)
			seedTaskBranch(t, r.pool, key, "b", branchB)
			prA := record.PullRequest{Issue: key, Repo: root.GitHubRepo, Number: 42, Branch: branchA, HeadSHA: headOne, Base: "main",
				State: record.PullRequestOpen, Failing: []string{}}
			prB := record.PullRequest{Issue: key, Repo: root.GitHubRepo, Number: 45, Branch: branchB, HeadSHA: "head-b", Base: "main",
				State: record.PullRequestOpen, Failing: []string{}}
			seedPR(t, r.pool, prA)
			seedPR(t, r.pool, prB)
			for _, open := range []struct {
				task string
				pr   *record.PullRequest
			}{{"a", &prA}, {"b", &prB}} {
				factTx(t, r.pool, r.engine, func(ctx context.Context, tx pgx.Tx) error {
					issue, err := r.engine.store.Issue(ctx, tx, key)
					if err != nil || issue == nil {
						return fmt.Errorf("read %s: %v", key, err)
					}
					s, err := r.engine.scopeOf(ctx, tx, *issue, open.task)
					if err != nil {
						return err
					}
					return r.engine.giveRetroBesideMerge(ctx, tx, s, open.pr, false)
				})
			}
			var agents []string
			seedRecord(t, r.pool, func(tx pgx.Tx) error {
				rows, err := tx.Query(t.Context(), `select agent from task_retros where issue = $1 and generation = $2 and opened_at is not null and ended_at is null order by task`, key, int64(generation))
				if err != nil {
					return err
				}
				agents, err = pgx.CollectRows(rows, pgx.RowTo[string])
				return err
			})
			if len(agents) != 2 || agents[0] == "" || agents[0] != agents[1] {
				t.Fatalf("the open retros of %s are worked by %v, want both by one agent (the premise)", key, agents)
			}
			seedRecord(t, r.pool, func(tx pgx.Tx) error {
				_, err := tx.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
					state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_retro_run, serving_retro_task)
					values ($1, 'legion', $2, $2, 'implementer', $3, 'ses', '/sessions/ses.jsonl', 'working', 0, 0, 0, 0, $3, $4)
					on conflict (token) do update set serving_retro_run = excluded.serving_retro_run, serving_retro_task = excluded.serving_retro_task`,
					agents[0], key, int64(generation), serves)
				return err
			})
			report := intake.DefectReport{Issue: key, Role: claim.RoleImplementer, By: claim.Token(agents[0]), Text: "The retry never stops.", Head: headOne}
			result := r.apply("retro-defect", report)
			if serves == "b" && (result.Refusal != nil || result.Defect == nil) {
				t.Fatalf("the defect of the worker serving b's retro = %+v (refusal %q), want it recorded", result, refusalCode(result))
			}
			if serves == "c" && refusalCode(result) != "DEFECT_CALLER_NOT_ALLOWED" {
				t.Fatalf("the defect of a worker serving no open retro = %+v, want DEFECT_CALLER_NOT_ALLOWED", result)
			}
		})
	}
}
