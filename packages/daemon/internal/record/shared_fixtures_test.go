package record

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

const (
	planOwner   claim.Token = "legion-legion-legion-208-architect"
	otherOwner  claim.Token = "legion-legion-legion-300-architect"
	planIssue               = "LEGION-208"
	planAuthor              = "artifact-plan-208"
	planStepOne             = "implementer"
)

var planGivenAt = time.Date(2026, 11, 17, 3, 0, 0, 0, time.UTC)

func planRole(issue string, generation uint64, version int, name string) PlanRole {
	return PlanRole{
		Issue: issue, Generation: generation, Role: name, PlanVersion: version,
		Type: "testing", Model: "listed-model", Prompt: "# " + name + "\n\nProbe the change.\n",
	}
}

func ownersPlan(issue string, generation uint64, version int, givenBy claim.Token, at time.Time) (PlanVersion, []PlanTask, []PlanStep) {
	v := PlanVersion{Issue: issue, Generation: generation, Version: version, ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: givenBy, GivenAt: at}
	tasks := []PlanTask{{
		Issue: issue, Generation: generation, Task: "a", PlanVersion: version, BlockText: "Build the widget.",
		Needs: []string{"b"}, Merges: true,
		StepsByDefault: true, State: TaskWaiting,
	}}
	steps := []PlanStep{
		{Issue: issue, Generation: generation, Task: "a", Position: 1, Role: planStepOne, Type: "implementation", AgentKey: "fast"},
		{Issue: issue, Generation: generation, Task: "a", Position: 2, Role: "reviewer", Type: "review"},
	}
	return v, tasks, steps
}

func putPlan(t *testing.T, tx pgx.Tx, v PlanVersion, tasks []PlanTask, steps []PlanStep) {
	t.Helper()
	if err := NewStore().PutPlan(context.Background(), tx, v, tasks, steps); err != nil {
		t.Fatalf("put version %d of the plan of %s at generation %d: %v", v.Version, v.Issue, v.Generation, err)
	}
	stored := readPlan(t, tx, v.Issue, v.Generation)
	for i := range tasks {
		row, ok := stored.TaskOf(tasks[i].Task)
		if !ok {
			t.Fatalf("the written plan holds no task %s", tasks[i].Task)
		}
		tasks[i].ID = row.ID
	}
}

func readPlan(t *testing.T, tx pgx.Tx, issue string, generation uint64) *StoredPlan {
	t.Helper()
	plan, err := NewStore().Plan(context.Background(), tx, issue, generation)
	if err != nil {
		t.Fatalf("read the plan of %s at generation %d: %v", issue, generation, err)
	}
	return plan
}

func seedHeldTask(ctx context.Context, tx pgx.Tx, task TaskID, reason HoldReason) error {
	describe := fmt.Sprintf("seed task %s of %s at generation %d held for %q", task.id, task.issue, task.generation, reason)
	tag, err := tx.Exec(ctx, `update plan_tasks set state = 'held', hold_reason = $4
		where issue = $1 and generation = $2 and task = $3 and state in ('running', 'held')`, task.issue, int64(task.generation), task.id, string(reason))
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s: the plan holds no such task that is running or held", describe)
	}
	return nil
}

func chainIssue(key, tree, parent string, stands phase.Phase, status string) Issue {
	issue := Issue{Key: key, Tree: tree, Project: "LEGION", Title: key, Phase: stands, Generation: 1,
		Status: status, DispatchStatus: status, Rank: key, HandedOver: true,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	if parent != "" {
		issue.Parent = ParentOf(parent)
	}
	return issue
}

func recordOf(members []Issue, key string) Issue {
	for _, member := range members {
		if member.Key == key {
			return member
		}
	}
	return Issue{}
}

func inLine(line []LineEntry, key string) bool {
	for _, entry := range line {
		if entry.Issue.Key == key {
			return true
		}
	}
	return false
}

func withPriority(issue Issue, priority Priority) Issue {
	issue.Priority = priority
	return issue
}

func keysOf(issues []Issue) []string {
	keys := make([]string, len(issues))
	for i, issue := range issues {
		keys[i] = issue.Key
	}
	return keys
}
