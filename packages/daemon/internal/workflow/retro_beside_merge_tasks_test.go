package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// heldParentOfTwoTasks seeds the terminal wait on the children that store migration
// 20261222065143_obsolete_holds leaves for an earlier release's hold of the task that merges in a
// two-task owner plan: task a is done, its pull request #42 merged on the issue branch; task b
// depends on a and runs at its merge, whose start the wait holds (record.ChildrenWait at merging,
// owned by b, with no saved text or children), with #45 open on its own branch. The child's
// departure and then the reconciliation the admission pass runs (ReconcileChildrenWait, which the
// admission stub of these fixtures does not run) end the wait. The helper returns the store, the
// engine and the outbox mark taken before that departure.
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
		issue, err := st.Issue(t.Context(), tx, root.Key)
		if err != nil || issue == nil {
			return fmt.Errorf("read %s before its wait: %v (recorded %t)", root.Key, err, issue != nil)
		}
		issue.SetChildrenWait(&record.ChildrenWait{Owner: storedTaskID(t, tx, st, root.Key, root.Generation, "b"),
			Start: phase.Merging, Since: stepClock, Children: []string{}})
		return st.PutStanding(t.Context(), tx, *issue, record.PhaseCopy{Phase: issue.Phase, Hold: issue.Hold})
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
	if wait := held.ChildrenWait; held.Phase != phase.AwaitingChildren || wait == nil || wait.Owner.String() != "b" || wait.Start != phase.Merging {
		t.Fatalf("seeded parent stands in %s with wait %+v, want awaiting_children, b's start of merging held", held.Phase, held.ChildrenWait)
	}
	mark := lastOutboxID(t, pool)
	childLeavesDone(t, pool, engine)
	if !reconcileTerminalChildrenWait(t, pool, engine, root.Key) {
		t.Fatalf("the child's leave did not release %s's saved merge", root.Key)
	}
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

// The end of the terminal wait on a plan of two tasks (heldParentOfTwoTasks)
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
