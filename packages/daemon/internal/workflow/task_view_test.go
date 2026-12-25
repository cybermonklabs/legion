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
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type planTask struct {
	id           string
	steps        []string
	agents       []claim.Agent
	needs        []string
	state        record.TaskState
	place        record.TaskPlace
	doesNotMerge bool
}

func seedTasks(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, tasks ...planTask) {
	t.Helper()
	v := record.PlanVersion{Issue: key, Generation: generation, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: claim.Token(treeRoleToken(t, key, claim.RoleArchitect)), GivenAt: stepClock}
	roles := plan.BuiltinRoles()
	var rows []record.PlanTask
	var steps []record.PlanStep
	for _, task := range tasks {
		rows = append(rows, record.PlanTask{Issue: key, Generation: generation, Task: task.id, PlanVersion: 1, BlockText: "Do " + task.id + ".",
			Needs: task.needs, State: task.state, Place: task.place, DoesNotMerge: task.doesNotMerge})
		for i, word := range task.steps {
			role, agentKey, joined := stepWord(word)
			steps = append(steps, record.PlanStep{Issue: key, Generation: generation, Task: task.id, Position: i + 1, Role: role, AgentKey: agentKey,
				Type: seedTypeOf(roles, role), Agent: task.agents[i], Together: joined})
		}
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		if err := records.PutPlan(ctx, tx, v, rows, steps); err != nil {
			return err
		}
		if err := records.PutPlanRoles(ctx, tx, key, generation, 1, planRolesOf(key, generation, 1, steps, nil)); err != nil {
			return err
		}
		for _, task := range tasks {
			if !task.state.StepsPassed() {
				continue
			}
			head := "head-" + task.id
			if err := records.SetPassedHead(ctx, tx, key, generation, task.id, head); err != nil {
				return err
			}
			if err := records.SetJoinedHeads(ctx, tx, key, generation, task.id, head, nil); err != nil {
				return err
			}
		}
		return nil
	})
	standAsRows(t, pool, key)
}

func stepWord(word string) (role, key string, together bool) {
	together = strings.HasPrefix(word, plan.JoinMark)
	role, key, _ = strings.Cut(strings.TrimPrefix(word, plan.JoinMark), ":")
	return role, key, together
}

func seedTypeOf(roles map[string]plan.RoleDef, role string) plan.Type {
	if def, ok := roles[role]; ok {
		return def.Type
	}
	return testRoleTypes[role]
}

func onTask(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string, act func(ctx context.Context, tx pgx.Tx, s TaskScope) error) {
	t.Helper()
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("the store holds no %s", key)
		}
		s, err := engine.scopeOf(ctx, tx, *issue, task)
		if err != nil {
			return err
		}
		return act(ctx, tx, s)
	})
}

func taskMovesRaw(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string, trigger TriggerKind, reason string) {
	t.Helper()
	onTask(t, pool, engine, key, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		pr, err := engine.scopePullRequest(ctx, tx, s)
		if err != nil {
			return err
		}
		row, err := engine.phaseRowOn(ctx, tx, s.issue, s.walk, s.walk.endingRole(s.at()))
		if err != nil {
			return err
		}
		return engine.transition(ctx, tx, s, trigger, record.TaskPlace{}, row, pr, reason)
	})
}

func taskMoves(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string, trigger TriggerKind, reason string) {
	t.Helper()
	taskMovesRaw(t, pool, engine, key, task, trigger, reason)
}

func tasksOf(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) map[string]record.PlanTask {
	t.Helper()
	issue := issueOf(t, pool, engine, key)
	var stored *record.StoredPlan
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stored, err = engine.store.Plan(ctx, tx, key, issue.Generation)
		return err
	})
	if stored == nil {
		t.Fatalf("%s has no plan at generation %d", key, issue.Generation)
	}
	return tasksIn(stored)
}

func assertTask(t *testing.T, tasks map[string]record.PlanTask, task string, state record.TaskState, place record.TaskPlace) {
	t.Helper()
	got, ok := tasks[task]
	if !ok || got.State != state || got.Place != place {
		t.Fatalf("task %s is %s at %+v (held by the plan: %t), want %s at %+v", task, got.State, got.Place, ok, state, place)
	}
}

func TestAWriteOfAViewWritesTheIssuesDerivedPhase(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	root.Status = "needs_review"
	seedIssue(t, pool, root)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer-2", "reviewer-2"}, state: record.TaskRunning, place: stepPlace(2)},
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-3"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	seedTaskPRs(t, pool, root.Key, "a")

	taskMoves(t, pool, engine, root.Key, "b", TriggerReviewRejected, changesBody)

	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))
	assertTask(t, tasks, "b", record.TaskRunning, stepPlace(1))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing || issue.Hold != nil || issue.Status != "in_progress" {
		t.Fatalf("%s after b's review requested changes stands in %s (hold %+v) with status %q, want implementing with in_progress", root.Key, issue.Phase, issue.Hold, issue.Status)
	}
	if writes := statusWrites(t, pool, root.Key); len(writes) != 1 || writes[0].Status != "in_progress" {
		t.Fatalf("the status writes of %s = %+v, want the one of in_progress", root.Key, writes)
	}

	taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")

	tasks = tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskRunning, stepPlace(2))
	assertTask(t, tasks, "b", record.TaskRunning, stepPlace(1))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing || issue.Hold != nil || issue.Status != "in_progress" {
		t.Fatalf("%s after a's implementation passed stands in %s (hold %+v) with status %q, want implementing, where b stands, with in_progress",
			root.Key, issue.Phase, issue.Hold, issue.Status)
	}
	if writes := statusWrites(t, pool, root.Key); len(writes) != 1 {
		t.Fatalf("the status writes of %s = %+v, want the one of in_progress and no needs_review: b still implements", root.Key, writes)
	}
}

func TestAMoveOfThePlansOneTaskWritesTheIssueInItsTasksPhase(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Reviewing)
	root.Status = "needs_review"
	seedIssue(t, pool, root)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)})

	taskMoves(t, pool, engine, root.Key, "a", TriggerReviewRejected, changesBody)

	assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskRunning, stepPlace(1))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing || issue.Hold != nil || issue.Status != "in_progress" {
		t.Fatalf("%s after a's review requested changes stands in %s (hold %+v) with status %q, want implementing with in_progress", root.Key, issue.Phase, issue.Hold, issue.Status)
	}
	if writes := statusWrites(t, pool, root.Key); len(writes) != 1 || writes[0].Status != "in_progress" {
		t.Fatalf("the status writes of %s = %+v, want the one of in_progress", root.Key, writes)
	}

	taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")

	assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskRunning, stepPlace(2))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Reviewing || issue.Hold != nil || issue.Status != "needs_review" {
		t.Fatalf("%s after a's implementation passed stands in %s (hold %+v) with status %q, want reviewing with needs_review", root.Key, issue.Phase, issue.Hold, issue.Status)
	}
	if writes := statusWrites(t, pool, root.Key); len(writes) != 2 || writes[1].Status != "needs_review" {
		t.Fatalf("the status writes of %s = %+v, want in_progress and then needs_review", root.Key, writes)
	}
}
