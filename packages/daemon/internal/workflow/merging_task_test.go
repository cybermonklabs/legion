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

type mergeShape struct {
	attests bool
	tasks   []planTask
}

func seedMergeShape(t *testing.T, shape mergeShape) (*pgxpool.Pool, *Engine, record.Issue, map[string]claim.Token) {
	t.Helper()
	openPool := migratedPool
	if shape.attests {
		openPool = attestationPool
	}
	pool, engine := openPool(t), returnEngine()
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
		if task.state != record.TaskRunning {
			continue
		}
		if task.place.Kind == record.PlaceStep {
			token := agentClaim(t, root.Key, task.agents[task.place.Position-1])
			seedRunAt(t, pool, root.Key, root.Generation, task.place.StepPlace(task.id), token,
				record.RunEntry{Entry: 1, Task: "Continue implementing."}, stepClock, true)
			continue
		}
		if task.place.Kind != record.PlaceMerge {
			continue
		}
		mergers[task.id] = seedSuspendedAgent(t, pool, root.Key, claim.RoleMerger, claim.NumberedAgentName(claim.RoleMerger, claim.FirstAgentNumber+i))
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

func atMerge(id string, state record.TaskState, needs ...string) planTask {
	return planTask{id: id, steps: []string{"implementer"}, agents: []claim.Agent{claim.Agent("implementer-" + id)}, needs: needs,
		state: state, place: record.TaskPlace{Kind: record.PlaceMerge}}
}

func atStep(id string, state record.TaskState) planTask {
	return planTask{id: id, steps: []string{"implementer"}, agents: []claim.Agent{claim.Agent("implementer-" + id)}, state: state, place: stepPlace(1)}
}

func TestTheMergeOfTheOneTaskAtItsMergeMovesItsIssueOn(t *testing.T) {
	t.Parallel()
	pool, engine := migratedPool(t), returnEngine()
	root := stepRoot(t, pool, phase.Merging)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskDone, place: stepPlace(1), doesNotMerge: true},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskRunning,
			place: record.TaskPlace{Kind: record.PlaceMerge}})
	seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().DeletePullRequest(t.Context(), tx, root.Repo, 42) })
	seedTaskPRs(t, pool, root.Key, "a", "b")
	merger := seedSuspendedAgent(t, pool, root.Key, claim.RoleMerger, claim.NumberedAgentName(claim.RoleMerger, claim.FirstAgentNumber))
	seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "b", Kind: record.PlaceMerge}, merger,
		record.RunEntry{Entry: 1, Task: "Merge the pull request."}, stepClock, true)
	mustSpend(t, "the merge of b's pull request", applyFacts(t, pool, engine)("merged-b",
		intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 45, MergeSHA: "merge-b", HeadSHA: "head-b"}))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Verifying && issue.Phase != phase.Done || issue.Hold != nil {
		t.Fatalf("%s after the merge of b's pull request stands %s, want verifying or done, unheld", root.Key, sinksSeen(t, pool, engine, root.Key))
	}
}

func TestATaskAtItsMergeBesideATaskWithWorkStartsItsMerger(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		shape mergeShape
	}{
		{name: "two tasks that no task needs, the other with work", shape: mergeShape{attests: true,
			tasks: []planTask{atStep("a", record.TaskRunning), atMerge("b", record.TaskRunning)}}},
		{name: "control: one task that no task needs", shape: mergeShape{
			tasks: []planTask{atStep("a", record.TaskDone), atMerge("b", record.TaskRunning, "a")}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine, root, mergers := seedMergeShape(t, tc.shape)
			if issue := issueOf(t, pool, engine, root.Key); issue.Phase == phase.Held || issue.Hold != nil {
				t.Fatalf("%s after the boot stands %s, want it unheld", root.Key, sinksSeen(t, pool, engine, root.Key))
			}
			a := tc.shape.tasks[0]
			assertTask(t, tasksOf(t, pool, engine, root.Key), "a", a.state, a.place)
			pr := ownTaskPullRequest(t, pool, "a")
			impl := rowStep{task: "a", place: 1}
			attempt := roleEntryRuns(t, pool, root.Key, claim.RoleImplementer)[impl]
			if a.state == record.TaskRunning && (pr.State != record.PullRequestOpen || attempt.Mark != record.RunOpen) {
				t.Fatalf("a's work before the retry has pull request %+v and run %+v, want both open", pr, attempt)
			}
			mark := lastOutboxID(t, pool)
			mustSpend(t, "the operator's retry of b's merger", applyFacts(t, pool, engine)("retry",
				intake.RestartPhase{Issue: root.Key, Role: claim.RoleMerger, Claim: mergers["b"]}))
			starts := phaseStartsOf(supervisesSince(t, pool, root.Key, mark), phase.Merging)
			if len(starts) != 1 || starts[0].Role != claim.RoleMerger || starts[0].PlanTask != "b" {
				t.Fatalf("the merger's starts after the retry = %+v, want one start of b's merger; the issue: %s",
					starts, sinksSeen(t, pool, engine, root.Key))
			}
			assertTask(t, tasksOf(t, pool, engine, root.Key), "a", a.state, a.place)
			kept := roleEntryRuns(t, pool, root.Key, claim.RoleImplementer)[impl]
			if kept.Ref != attempt.Ref || kept.Mark != attempt.Mark {
				t.Fatalf("retrying b's merger changed a's implementation from %+v to %+v", attempt, kept)
			}
		})
	}
}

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
