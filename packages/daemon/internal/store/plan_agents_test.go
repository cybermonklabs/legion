package store

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The agents of an issue's plan the sandbox runtime builds its pod's slots from are the agents of
// the plan in force, each named by the one rule of a stored step (plan.StoredAgentName): the plan in
// force is the issue's generation's, so a step of an earlier generation names no agent; a step of
// the key owner names none, whatever it holds; every other step holds its name; and each agent
// carries the role of its first step. An issue of another project's record, and one with no plan
// rows, have none.
func TestThePlanAgentsAreTheAgentsOfThePlanInForce(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	records := record.NewStore()
	givenAt := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
	issue := func(key, project string, generation uint64) record.Issue {
		return record.Issue{Key: key, Tree: key, Project: project, Title: key, Phase: phase.Implementing, Generation: generation,
			Status: "in_progress", Rank: "A", LastDispatchSeq: 1,
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	}
	put := func(tx pgx.Tx, key string, generation uint64, steps []record.PlanStep) error {
		owner, err := claim.NewToken("legion", key, claim.RoleArchitect)
		if err != nil {
			return err
		}
		v := record.PlanVersion{Issue: key, Generation: generation, Version: 1, ArtifactID: "plan-artifact",
			Source: record.PlanSourceOwner, GivenBy: owner, GivenAt: givenAt}
		task := record.PlanTask{Issue: key, Generation: generation, Task: "t", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting}
		for i := range steps {
			steps[i].Issue, steps[i].Generation, steps[i].Task, steps[i].Position = key, generation, "t", i+1
		}
		return records.PutPlan(ctx, tx, v, []record.PlanTask{task}, steps)
	}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, seeded := range []record.Issue{issue("LEGION-208", "LEGION", 2), issue("LEGION-209", "LEGION", 1), issue("OTHER-7", "OTHER", 1)} {
			if err := records.PutIssue(ctx, tx, seeded); err != nil {
				return err
			}
		}
		if err := put(tx, "LEGION-208", 1, []record.PlanStep{
			{Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer"},
			{Role: "tester", Type: plan.TypeTesting, Agent: "tester-3"},
		}); err != nil {
			return err
		}
		if err := put(tx, "LEGION-208", 2, []record.PlanStep{
			{Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer"},
			{Role: "reviewer", Type: plan.TypeReview, Agent: "reviewer"},
			{Role: "tester", Type: plan.TypeTesting, AgentKey: "a", Agent: "implementer"},
			{Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer-2"},
			{Role: "acceptance", Type: plan.TypeReview, AgentKey: "owner", Agent: "acceptance"},
		}); err != nil {
			return err
		}
		return put(tx, "OTHER-7", 1, []record.PlanStep{{Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer-9"}})
	}); err != nil {
		t.Fatalf("seed the issues and their plans: %v", err)
	}

	want := map[claim.Agent]claim.Role{"implementer": claim.RoleImplementer, "reviewer": claim.RoleReviewer, "implementer-2": claim.RoleImplementer}
	got, err := st.PlanAgents(ctx, "legion", "LEGION-208")
	if err != nil || !maps.Equal(got, want) {
		t.Fatalf("PlanAgents(LEGION-208) = %v, %v; want %v", got, err, want)
	}
	for _, key := range []string{"LEGION-209", "OTHER-7"} {
		if got, err := st.PlanAgents(ctx, "legion", key); err != nil || len(got) != 0 {
			t.Errorf("PlanAgents(%s) = %v, %v; want none", key, got, err)
		}
	}
}

// The agents of the plan in force hold the sub-owner of each task whose block names an owner, an
// agent of its own that works no step (plan.SubOwnerAgent), once, with the role of a sub-owner's
// claim (claim.RoleSubOwner), beside the agent of each step as NameAgents names it: task f names the
// owner architect and has no steps, its part f1 runs an implementer, and h, which needs f, runs an
// implementer and a reviewer, so the steps' agents are implementer, implementer-2 and reviewer. A
// task with an owner of an earlier generation names no agent of the plan in force. So the issue's
// pod is built with the slot of f's sub-owner (the sandbox runtime's issueSlots), and the update
// round of a pod built before it adds that slot (slotsDrift).
//
// The control: PlanAgents without the sub-owners, the steps alone, answers no sub-owner-f, and the
// first assertion fails.
func TestThePlanAgentsHoldEachSubOwner(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	records := record.NewStore()
	const key = "LEGION-210"
	givenAt := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	owner, err := claim.NewToken("legion", key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	put := func(tx pgx.Tx, generation uint64, tasks []record.PlanTask, steps []record.PlanStep) error {
		v := record.PlanVersion{Issue: key, Generation: generation, Version: 1, ArtifactID: "plan-artifact",
			Source: record.PlanSourceOwner, GivenBy: owner, GivenAt: givenAt}
		for i := range tasks {
			tasks[i].Issue, tasks[i].Generation, tasks[i].PlanVersion = key, generation, 1
			tasks[i].BlockText, tasks[i].State = "Work on "+tasks[i].Task+".", record.TaskWaiting
		}
		for i := range steps {
			steps[i].Issue, steps[i].Generation = key, generation
		}
		return records.PutPlan(ctx, tx, v, tasks, steps)
	}
	steps := record.NameAgents(nil, nil, nil, []record.PlanStep{
		{Task: "f1", Position: 1, Role: "implementer", Type: plan.TypeImplementation},
		{Task: "h", Position: 1, Role: "implementer", Type: plan.TypeImplementation},
		{Task: "h", Position: 2, Role: "reviewer", Type: plan.TypeReview},
	})
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutIssue(ctx, tx, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Phase: phase.Implementing,
			Generation: 2, Status: "in_progress", Rank: "A", LastDispatchSeq: 1,
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}); err != nil {
			return err
		}
		if err := put(tx, 1, []record.PlanTask{{Task: "g", OwnerRole: "architect"}}, nil); err != nil {
			return err
		}
		return put(tx, 2, []record.PlanTask{
			{Task: "f", OwnerRole: "architect"},
			{Task: "f1", PartOf: "f"},
			{Task: "h", Needs: []string{"f"}},
		}, steps)
	}); err != nil {
		t.Fatalf("seed %s and its plans: %v", key, err)
	}

	got, err := st.PlanAgents(ctx, "legion", key)
	if err != nil {
		t.Fatalf("PlanAgents(%s): %v", key, err)
	}
	subOwner := plan.SubOwnerAgent("f")
	if role, held := got[subOwner]; !held || role != claim.RoleSubOwner {
		t.Fatalf("PlanAgents(%s) = %v, want the sub-owner of f, %s, of the role %s", key, got, subOwner, claim.RoleSubOwner)
	}
	want := map[claim.Agent]claim.Role{subOwner: claim.RoleSubOwner}
	for _, step := range steps {
		if _, named := want[step.Agent]; !named {
			want[step.Agent] = claim.Role(step.Role)
		}
	}
	if named := []claim.Agent{steps[0].Agent, steps[1].Agent, steps[2].Agent}; named[0] != "implementer" || named[1] != "implementer-2" || named[2] != "reviewer" {
		t.Fatalf("NameAgents named the steps %v, want implementer, implementer-2 and reviewer", named)
	}
	if !maps.Equal(got, want) {
		t.Errorf("PlanAgents(%s) = %v, want %v: the sub-owner of f and the agent of each step, each once, and no sub-owner of g", key, got, want)
	}
}
