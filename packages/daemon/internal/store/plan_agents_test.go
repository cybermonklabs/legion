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
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// The inventory contains the effective non-owner claim slots of the current generation.
// A keyed step on another role uses that role's own slot, while an own-role numbered agent
// keeps its number. A legacy non-owner step with no stored name uses its role's own slot.
// Earlier generations, other projects and absent plans contribute nothing.
func TestThePlanAgentsAreTheAgentsOfThePlanInForce(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	records := record.NewStore()
	givenAt := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
	issue := func(key, project string, generation uint64) record.Issue {
		return record.Issue{Key: key, Tree: key, Project: project, Title: key, Generation: generation,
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
			{Role: "planner", Type: plan.TypePlanning, Agent: ""},
			{Role: "acceptance", Type: plan.TypeReview, AgentKey: "owner", Agent: "acceptance"},
		}); err != nil {
			return err
		}
		if err := put(tx, "OTHER-7", 1, []record.PlanStep{{Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer-9"}}); err != nil {
			return err
		}
		// Each issue is seeded over its plan's rows (recordtest.SeedAt), in implementing, but the
		// one with no plan rows, which stands at admitted: a working phase stands on plan rows.
		for _, seeded := range []struct {
			issue record.Issue
			at    phase.Phase
		}{{issue("LEGION-208", "LEGION", 2), phase.Implementing}, {issue("LEGION-209", "LEGION", 1), phase.Admitted},
			{issue("OTHER-7", "OTHER", 1), phase.Implementing}} {
			if _, err := recordtest.SeedAt(ctx, tx, records, seeded.issue, seeded.at); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the issues and their plans: %v", err)
	}

	want := map[claim.Agent]claim.Role{"implementer": claim.RoleImplementer, "reviewer": claim.RoleReviewer, "tester": claim.RoleTester, "implementer-2": claim.RoleImplementer, "planner": claim.RolePlanner}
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

// NameAgents keeps key identity across roles, but the inventory must follow RunsAsAgent,
// as PlaceClaim does, rather than collapse both steps onto the key's stored name.
func TestThePlanInventoryIncludesEveryEffectiveSlotOfASharedKey(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Project: "LEGION", Title: "Probe",
		Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "A", LastDispatchSeq: 1,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	steps := record.NameAgents(nil, nil, nil, []record.PlanStep{
		{Issue: issue.Key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation, AgentKey: "a"},
		{Issue: issue.Key, Generation: 1, Task: "a", Position: 2, Role: "prober", Type: plan.TypeTesting, AgentKey: "a"},
		{Issue: issue.Key, Generation: 1, Task: "a", Position: 3, Role: "acceptance", Type: plan.TypeReview, AgentKey: "owner"},
	})
	if steps[0].Agent != "implementer" || steps[1].Agent != "implementer" || plan.RunsAsAgentName("prober", steps[1].AgentKey, steps[1].Agent) != "prober" || steps[2].AgentName() != "" {
		t.Fatalf("the production naming premise = %+v", steps)
	}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutIssue(ctx, tx, issue); err != nil {
			return err
		}
		if err := records.PutPlan(ctx, tx, record.PlanVersion{Issue: issue.Key, Generation: 1, Version: 1,
			ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenBy: "legion-legion-legion-208-architect", GivenAt: time.Now().UTC()},
			[]record.PlanTask{{Issue: issue.Key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build and probe.", State: record.TaskWaiting}}, steps); err != nil {
			return err
		}
		return records.PutPlanRoles(ctx, tx, issue.Key, 1, 1, []record.PlanRole{{Issue: issue.Key, Generation: 1, PlanVersion: 1,
			Role: "prober", Type: plan.TypeTesting, Prompt: "Probe the change."}})
	}); err != nil {
		t.Fatal(err)
	}
	want := map[claim.Agent]claim.Role{"implementer": claim.RoleImplementer, "prober": "prober"}
	if got, err := st.PlanAgents(ctx, "legion", issue.Key); err != nil || !maps.Equal(got, want) {
		t.Fatalf("PlanAgents = %v, %v, want %v", got, err, want)
	}
}
