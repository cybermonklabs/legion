package workflow

import (
	"context"
	"encoding/json"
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

// heldParentOfTwoTasks seeds a legacy child hold on the task that merges in a two-task owner plan.
// Task a is done; its pull request #42 merged on the issue branch. Task b depends on a and is held
// at its merge, with #45 open on its own branch. The child's departure drives the legacy release.
// The helper returns the store, the engine and the outbox mark taken before that departure.
func heldParentOfTwoTasks(t *testing.T) (*pgxpool.Pool, *Engine, int64) {
	t.Helper()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Reviewing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer-2", "reviewer"}, needs: []string{"a"},
			state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceMerge}})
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
		return st.HoldTask(t.Context(), tx, storedTaskID(t, tx, st, root.Key, root.Generation, "b"), record.HoldForChildren)
	})
	standAsRows(t, pool, root.Key)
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

	held := issueOf(t, pool, engine, root.Key)
	if held.Phase != phase.Held || held.Hold == nil || held.Hold.From != phase.Merging || held.Hold.Reason != record.HoldForChildren {
		t.Fatalf("seeded parent stands in %s with hold %+v, want held from merging for its children", held.Phase, held.Hold)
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

// The release of a stored child hold on a plan of two tasks (heldParentOfTwoTasks)
// reads the pull request of the task that merges, b's #45, and not the pull request on the issue's
// own branch, task a's #42, which merged: the parent moves into merging with b at its merge, the
// merger's start names #45 and b's plan task, and the retro beside it names #45 too. The merge a
// move into merging finds made (record.MergedInMerging, mergeClosesAtMove) is b's, which is open,
// so the merger starts and nothing closes.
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
	openRetro := func(task string) {
		t.Helper()
		factTx(t, r.pool, r.engine, func(ctx context.Context, tx pgx.Tx) error {
			issue, err := r.engine.store.Issue(ctx, tx, key)
			if err != nil {
				return err
			}
			if issue == nil {
				return fmt.Errorf("the retro fixture holds no issue %s", key)
			}
			_, retro, err := r.engine.coreEvents.SelectMergeEntry(ctx, tx, *issue, task, false)
			if err != nil {
				return err
			}
			return r.engine.WriteEntryRetro(ctx, tx, *issue, retro)
		})
	}
	mark := lastOutboxID(t, r.pool)
	startA := r.engine.now()
	openRetro("a")
	r.at(time.Minute)
	startB := r.engine.now()
	openRetro("b")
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
		return r.engine.writeEntryStart(ctx, tx, s, &prA, entryStart{into: phase.Merging, role: claim.RoleMerger, pull: decidedPull(&prA)})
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

// A busy merger's entry consumes its sign-off and opens its retro now. The unproved reason
// and the scoped merge-forward ask both stay on that start until a new engine starts it.
func TestABusyMergeEntryKeepsItsUnprovedReasonUntilTheSavedStart(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, logged := loggedEngine()
	root := stepRoot(t, pool, phase.Accepting)
	key, generation := root.Key, root.Generation
	merge := record.TaskPlace{Kind: record.PlaceMerge}
	steps := []string{"implementer", "acceptance:owner"}
	seedTasks(t, pool, key, generation,
		planTask{id: "a", needs: []string{"b"}, steps: steps, agents: []claim.Agent{"implementer", ""}, state: record.TaskRunning, place: merge},
		planTask{id: "b", steps: steps, agents: []claim.Agent{"implementer-2", ""}, state: record.TaskRunning, place: stepPlace(2)})
	const reason = "the earlier records do not prove this sign-off"
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `update plan_tasks set merges = true where issue = $1 and generation = $2 and task = 'b'`, key, int64(generation)); err != nil {
			return err
		}
		return engine.store.MarkRunStarted(t.Context(), tx, key, generation, root.Tree, engine.now(), true)
	})
	branchA, branchB := claim.IssueBranch(key), claim.IssueBranch(key)+".b"
	seedTaskBranch(t, pool, key, "a", branchA)
	seedTaskBranch(t, pool, key, "b", branchB)
	seedPR(t, pool, record.PullRequest{Issue: key, Repo: root.GitHubRepo, Number: 42, Branch: branchA, HeadSHA: "head-a", Base: "main", State: record.PullRequestOpen})
	seedPR(t, pool, record.PullRequest{Issue: key, Repo: root.GitHubRepo, Number: 45, Branch: branchB, HeadSHA: "head-b", Base: "main",
		State: record.PullRequestOpen, Mergeability: record.MergeabilityConflicting, MergeState: record.MergeStateDirty, ConflictingHead: "head-b"})
	onTask(t, pool, engine, key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return engine.writeEntryStart(ctx, tx, s, nil, entryStart{into: phase.Merging, role: claim.RoleMerger, entry: mergeEntryWrites{selectEntry: true}})
	})
	if got := phaseStartsOf(supervisesSince(t, pool, key, 0), phase.Merging); len(got) != 1 || got[0].PlanTask != "a" || got[0].AfterSignOff {
		t.Fatalf("before b's entry, starts = %+v; want only a's merger with no credit", got)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		// PostgreSQL keeps this microsecond, which the core's projected time does not.
		_, err := tx.Exec(t.Context(), `insert into step_sign_offs (issue, generation, task, kind, place, signed_at, unproved)
			values ($1, $2, 'b', 'step', 2, $3, $4)`, key, int64(generation), engine.now().Truncate(time.Millisecond).Add(time.Microsecond), reason)
		return err
	})
	mark := lastOutboxID(t, pool)
	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.coreEvents.Settle(ctx, tx, key, "busy-merge-entry")
	})
	readB := func(e *Engine, check func(record.PlanTask, []record.SignOff)) {
		t.Helper()
		seedRecord(t, pool, func(tx pgx.Tx) error {
			stored, err := e.store.Plan(t.Context(), tx, key, generation)
			if err != nil {
				return err
			}
			b, ok := stored.TaskOf("b")
			if !ok {
				t.Fatal("task b disappeared")
			}
			marks, err := record.SignOffsOf(t.Context(), tx, key)
			if err != nil {
				return err
			}
			check(b, marks)
			return nil
		})
	}
	readB(engine, func(b record.PlanTask, marks []record.SignOff) {
		if b.Place != merge || b.StepWait != record.StepWaitAgent || b.StartPull.Number != 45 ||
			b.SignOffUnproved != reason || b.AfterSignOff || len(marks) != 0 {
			t.Fatalf("entry left b at %v waiting %q with start %+v and marks %+v; want the original saved start and no mark", b.Place, b.StepWait, b.WaitedStart, marks)
		}
		if a := b.ForwardAsk; a == nil || a.Task != "b" || a.Number != 45 || a.Head != "head-b" || a.WaitEffect != b.AgentWaitEffect {
			t.Fatalf("b's saved merge-forward ask = %+v; want #45 at head-b bound to its original wait", a)
		}
	})
	starts := supervisesSince(t, pool, key, mark)
	if mergers, retros := phaseStartsOf(starts, phase.Merging), retroStartsOf(starts); len(mergers) != 0 ||
		len(retros) != 1 || retros[0].PlanTask != "b" || !strings.Contains(retros[0].Task, "#45") {
		t.Fatalf("while a occupies the merger: mergers %+v, retros %+v; want only b's retro on #45", mergers, retros)
	}
	if strings.Contains(logged.String(), UnprovedStartLine) {
		t.Fatal("the busy entry logged credit before the saved start")
	}
	const scopedAsk = string(record.OutboxKindScopedForwardAsk)
	if got := rowsSince(t, pool, key, scopedAsk, mark); len(got) != 0 {
		t.Fatalf("busy entry queued %d scoped merger asks; want the ask saved with b, not queued on a's turn", len(got))
	}

	reloaded, afterBoot := loggedEngine()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		id := storedTaskID(t, tx, reloaded.store, key, generation, "a")
		return reloaded.store.MoveTask(t.Context(), tx, id, merge, record.TaskDone)
	})
	wake := func() {
		factTx(t, pool, reloaded, func(ctx context.Context, tx pgx.Tx) error {
			return reloaded.coreEvents.AgentAvailable(ctx, tx, key, "release-b")
		})
	}
	releaseMark := lastOutboxID(t, pool)
	wake()
	wake()
	starts = supervisesSince(t, pool, key, releaseMark)
	if mergers, retros := phaseStartsOf(starts, phase.Merging), retroStartsOf(starts); len(mergers) != 1 ||
		mergers[0].PlanTask != "b" || mergers[0].AfterSignOff || !strings.Contains(mergers[0].Task, "#45") || len(retros) != 0 {
		t.Fatalf("release: mergers %+v, retros %+v; want b's saved start once without proved credit or a second retro", mergers, retros)
	}
	if logs := afterBoot.String(); strings.Count(logs, UnprovedStartLine) != 1 || !strings.Contains(logs, reason) {
		t.Fatalf("release log = %q; want the saved reason once", logs)
	}
	rows := rowsSince(t, pool, key, scopedAsk, releaseMark)
	if len(rows) != 1 {
		t.Fatalf("release queued %d scoped merger asks, want one", len(rows))
	}
	var ask record.ScopedForwardAsk
	if err := json.Unmarshal(rows[0].payload, &ask); err != nil {
		t.Fatal(err)
	}
	if ask.Target.Task != "b" || ask.Target.Entry != phaseStartsOf(starts, phase.Merging)[0].Entry ||
		ask.PullRequest != 45 || ask.Head != "head-b" {
		t.Fatalf("scoped merger ask = %+v; want b's just-started entry and #45 at head-b", ask)
	}
	readB(reloaded, func(b record.PlanTask, marks []record.SignOff) {
		if b.StepWait != record.StepWaitNone || b.SignOffUnproved != "" || b.ForwardAsk != nil || len(marks) != 0 {
			t.Fatalf("after release b kept %+v, wait %q, and marks %+v; want the original start spent", b.WaitedStart, b.StepWait, marks)
		}
	})
}
