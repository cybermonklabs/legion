package record

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

func TestIndependentAttesterIsRetainedOnlyForTheSameStepAssignment(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	inTx(t, st, func(tx pgx.Tx) {
		const issue = planIssue
		version := PlanVersion{Issue: issue, Generation: 1, Version: 1, ArtifactID: planAuthor,
			Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
		tasks := []PlanTask{{Issue: issue, Generation: 1, Task: "a", PlanVersion: 1, State: TaskWaiting},
			{Issue: issue, Generation: 1, Task: "b", PlanVersion: 1, Needs: []string{"a"}, State: TaskWaiting}}
		steps := []PlanStep{{Issue: issue, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation, AgentKey: "k", Agent: "implementer"},
			{Issue: issue, Generation: 1, Task: "b", Position: 1, Role: "reviewer", Type: plan.TypeReview, AgentKey: "k", Agent: "implementer"}}
		putPlan(t, tx, version, tasks, steps)
		reserved, err := NewStore().ReserveIndependentAttester(t.Context(), tx, steps[1])
		must(t, err)
		if reserved == "" || reserved == steps[0].Agent {
			t.Fatalf("reserved %q for the independent reviewer, want a distinct claim name", reserved)
		}
		version.Version++
		putPlan(t, tx, version, tasks, steps)
		p := readPlan(t, tx, issue, 1)
		for i, want := range []claim.Agent{"implementer", reserved} {
			if got := p.Steps[steps[i].Task][0].AgentName(); got != want {
				t.Fatalf("step of %s has agent %q after unchanged plan revision, want %q", steps[i].Task, got, want)
			}
		}
		version.Version++
		steps[1].AgentKey, steps[1].Agent = "new", "reviewer"
		putPlan(t, tx, version, tasks, steps)
		if got := readPlan(t, tx, issue, 1).Steps["b"][0].AgentName(); got != "reviewer" {
			t.Fatalf("reviewer kept agent %q after the plan changed its key, want reviewer", got)
		}
	})
}
