package record

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

const (
	planOwner   claim.Token = "legion-legion-legion-208-architect"
	otherOwner  claim.Token = "legion-legion-legion-300-architect"
	planIssue               = "LEGION-208"
	planAuthor              = "artifact-plan-208"
	planStepOne             = "implementer"
)

var planGivenAt = time.Date(2026, 11, 17, 3, 0, 0, 0, time.UTC)

var atFirstStep = TaskPlace{Kind: PlaceStep, Position: 1}

func implementerSteps(issue string, generation uint64, tasks ...string) []PlanStep {
	steps := make([]PlanStep, len(tasks))
	for i, task := range tasks {
		steps[i] = PlanStep{Issue: issue, Generation: generation, Task: task, Position: 1, Role: planStepOne, Type: "implementation"}
	}
	return steps
}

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
		Merges: true, StepsByDefault: true, State: TaskWaiting,
	}}
	steps := []PlanStep{
		{Issue: issue, Generation: generation, Task: "a", Position: 1, Role: planStepOne, Type: "implementation", AgentKey: "fast"},
		{Issue: issue, Generation: generation, Task: "a", Position: 2, Role: "reviewer", Type: "review"},
	}
	return v, tasks, steps
}

func joinedPlan(issue string, generation uint64) (PlanVersion, []PlanTask, []PlanStep) {
	v := PlanVersion{Issue: issue, Generation: generation, Version: 0, Source: PlanSourceDefault, GivenAt: planGivenAt}
	tasks := []PlanTask{{Issue: issue, Generation: generation, Task: plan.DefaultTask, BlockText: "The project's default steps.",
		StepsByDefault: true, State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 2}}}
	steps := []PlanStep{
		{Issue: issue, Generation: generation, Task: plan.DefaultTask, Position: 1, Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer"},
		{Issue: issue, Generation: generation, Task: plan.DefaultTask, Position: 2, Role: "tester", Type: plan.TypeTesting, Agent: "tester"},
		{Issue: issue, Generation: generation, Task: plan.DefaultTask, Position: 3, Role: "reviewer", Type: plan.TypeReview, Agent: "reviewer", Together: true},
		{Issue: issue, Generation: generation, Task: plan.DefaultTask, Position: 4, Role: "acceptance", Type: plan.TypeReview, AgentKey: "owner"},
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

var settledHeadsAt = time.Date(2026, 11, 20, 9, 30, 0, 0, time.UTC)

func settledEntry(head string, id int64) Settlement {
	return Settlement{Head: head, CheckRuns: []AttemptRun{{Name: "ci", ID: id, Head: head, Conclusion: RunSucceeded, GitHubConclusion: "success"}},
		Failing: []string{}, Generation: id, Snapshot: head + "-snapshot",
		Statuses: []CommitStatus{{Context: "deploy", State: CommitStatusSuccess, CreatedAt: settledHeadsAt, Head: head}}}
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
