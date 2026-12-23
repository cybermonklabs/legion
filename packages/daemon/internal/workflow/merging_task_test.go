package workflow

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// sinksSeen is what the tests below read of key once a fact applied, for a failure's message: where
// it stands, its linger, each task, the starts of the merger and the held notices.
func sinksSeen(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) string {
	t.Helper()
	issue := issueOf(t, pool, engine, key)
	var tasks []string
	for id, task := range tasksOf(t, pool, engine, key) {
		tasks = append(tasks, fmt.Sprintf("%s %s at %+v", id, task.State, task.Place))
	}
	linger := "none"
	if issue.LingerUntil != nil {
		linger = issue.LingerUntil.String()
	}
	return fmt.Sprintf("phase %s, hold %+v, status %s, linger until %s; tasks %v; merger starts %d; held notices %+v",
		issue.Phase, issue.Hold, issue.Status, linger, tasks, len(roleStartsOf(t, pool, key, claim.RoleMerger)),
		noticesOf(t, pool, key, "held"))
}

// mergeShape is a plan the merge tests below seed on LEGION-208 at merging: each task one
// implementer's step, each standing as the shape gives it, and each task at its merge with its own
// open pull request (seedTaskPRs, numbered from 44 in the order of tasks) and its merger's run open
// at the merge under a claim of its own. The plan's rows are written directly, so a shape may hold
// two or more tasks that no task needs, which intake refuses (plan.Supported). The issue's copy is
// written at merging with no hold, and the boot runs over it.
type mergeShape struct {
	attests bool
	tasks   []planTask
}

// seedMergeShape seeds shape and boots over it, and answers the engine, the issue and the merger
// claim of each task at its merge, by task.
func seedMergeShape(t *testing.T, shape mergeShape) (*pgxpool.Pool, *Engine, record.Issue, map[string]claim.Token) {
	t.Helper()
	pool := migratedPool(t)
	if shape.attests {
		pool = attestationPool(t)
	}
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Merging)
	seedTasks(t, pool, root.Key, root.Generation, shape.tasks...)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		if shape.attests {
			if err := records.MarkRunStarted(t.Context(), tx, root.Key, root.Generation, root.Key, stepClock, true); err != nil {
				return err
			}
		}
		return records.DeletePullRequest(t.Context(), tx, root.Repo, 42)
	})
	ids := make([]string, len(shape.tasks))
	for i, task := range shape.tasks {
		ids[i] = task.id
	}
	seedTaskPRs(t, pool, root.Key, ids...)
	mergers := map[string]claim.Token{}
	for i, task := range shape.tasks {
		if task.place.Kind != record.PlaceMerge || task.state != record.TaskRunning {
			continue
		}
		mergers[task.id] = seedReleasedAgent(t, pool, root.Key, claim.RoleMerger, claim.NumberedAgentName(claim.RoleMerger, claim.FirstAgentNumber+i))
		seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: task.id, Kind: record.PlaceMerge}, mergers[task.id],
			record.RunEntry{Entry: 1, Task: "Merge the pull request."}, stepClock, true)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		issue, err := records.Issue(t.Context(), tx, root.Key)
		if err != nil || issue == nil {
			return fmt.Errorf("read %s back: %v", root.Key, err)
		}
		return records.PutStanding(t.Context(), tx, *issue, record.PhaseCopy{Phase: phase.Merging})
	})
	rebooted(t, pool)
	applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 1})
	return pool, engine, root, mergers
}

// atMerge is task id, one implementer's step of an agent of its own, standing at its merge in state.
func atMerge(id string, state record.TaskState, needs ...string) planTask {
	return planTask{id: id, steps: []string{"implementer"}, agents: []claim.Agent{claim.Agent("implementer-" + id)}, needs: needs,
		state: state, place: record.TaskPlace{Kind: record.PlaceMerge}}
}

// atStep is task id at its first step in state.
func atStep(id string, state record.TaskState) planTask {
	return planTask{id: id, steps: []string{"implementer"}, agents: []claim.Agent{claim.Agent("implementer-" + id)}, state: state, place: stepPlace(1)}
}

// The merge of the one task at its merge moves its issue on, on a plan of two tasks that no task
// needs: a done, and b at its merge with its merger's run open. GitHub's merge of b's own pull
// request is the issue's merge (record.MergingTaskOf takes b, the one such task at its merge, a
// being done), so the issue leaves merging for verifying or done, unheld.
func TestTheMergeOfTheOneTaskAtItsMergeMovesItsIssueOn(t *testing.T) {
	t.Parallel()
	pool, engine := migratedPool(t), returnEngine()
	root := stepRoot(t, pool, phase.Merging)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskRunning,
			place: record.TaskPlace{Kind: record.PlaceMerge}})
	seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().DeletePullRequest(t.Context(), tx, root.Repo, 42) })
	seedTaskPRs(t, pool, root.Key, "a", "b")
	merger := seedReleasedAgent(t, pool, root.Key, claim.RoleMerger, claim.NumberedAgentName(claim.RoleMerger, claim.FirstAgentNumber))
	seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "b", Kind: record.PlaceMerge}, merger,
		record.RunEntry{Entry: 1, Task: "Merge the pull request."}, stepClock, true)
	mustSpend(t, "the merge of b's pull request", applyFacts(t, pool, engine)("merged-b",
		intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 45, MergeSHA: "merge-b", HeadSHA: "head-b"}))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Verifying && issue.Phase != phase.Done || issue.Hold != nil {
		t.Fatalf("%s after the merge of b's pull request stands %s, want verifying or done, unheld", root.Key, sinksSeen(t, pool, engine, root.Key))
	}
}

// A task at its merge whose plan holds another task that no task needs, and that other task still
// has work, is not held: the core keeps no stored hold of a plan's shape. The plan is stored
// directly to its rows, a's steps passed on a run of task attestation and b at its merge with its
// merger's run open, so a and b are two tasks that no task needs (record.MergingTaskOf names
// neither). After the boot the issue stands unheld, and the operator's retry of b's merger is taken
// and queues the merger's start of b. Before, the boot held the issue for its plan's two such tasks
// and the retry was refused, so no merger started. The control is a plan of one such task, b
// needing a, a done: the boot leaves it unheld and the same retry starts b's merger.
func TestATaskAtItsMergeBesideATaskWithWorkStartsItsMerger(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		shape mergeShape
	}{
		{name: "two tasks that no task needs, the other with work", shape: mergeShape{attests: true,
			tasks: []planTask{atStep("a", record.TaskPassed), atMerge("b", record.TaskRunning)}}},
		{name: "control: one task that no task needs", shape: mergeShape{
			tasks: []planTask{atStep("a", record.TaskDone), atMerge("b", record.TaskRunning, "a")}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine, root, mergers := seedMergeShape(t, tc.shape)
			if issue := issueOf(t, pool, engine, root.Key); issue.Phase == phase.Held || issue.Hold != nil {
				t.Fatalf("%s after the boot stands %s, want it unheld", root.Key, sinksSeen(t, pool, engine, root.Key))
			}
			mark := lastOutboxID(t, pool)
			mustSpend(t, "the operator's retry of b's merger", applyFacts(t, pool, engine)("retry",
				intake.RestartPhase{Issue: root.Key, Role: claim.RoleMerger, Claim: mergers["b"]}))
			starts := phaseStartsOf(supervisesSince(t, pool, root.Key, mark), phase.Merging)
			if len(starts) != 1 || starts[0].Role != claim.RoleMerger || starts[0].PlanTask != "b" {
				t.Fatalf("the merger's starts after the retry = %+v, want one start of b's merger; the issue: %s",
					starts, sinksSeen(t, pool, engine, root.Key))
			}
		})
	}
}

// A plan of one task that no task needs (plan.Supported), b needing a, a done and b at its merge:
// b takes the issue's merge (record.MergingTaskOf), so the issue stands at merging unheld after the
// boot, and the merge of b's pull request moves it on to verifying or done.
func TestTheMergeOfTheOneTaskThatNoTaskNeedsMovesItsIssueOn(t *testing.T) {
	t.Parallel()
	pool, engine, root, _ := seedMergeShape(t, mergeShape{tasks: []planTask{atStep("a", record.TaskDone), atMerge("b", record.TaskRunning, "a")}})
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Merging || issue.Hold != nil {
		t.Fatalf("%s after the boot stands %s, want merging, unheld", root.Key, sinksSeen(t, pool, engine, root.Key))
	}
	mustSpend(t, "the merge of b's pull request", applyFacts(t, pool, engine)("merged-b",
		intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 45, MergeSHA: "merge-b", HeadSHA: "head-b"}))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Verifying && issue.Phase != phase.Done || issue.Hold != nil {
		t.Fatalf("%s after the merge of b's pull request stands %s, want verifying or done, unheld", root.Key, sinksSeen(t, pool, engine, root.Key))
	}
}
