package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestNewPlanRowsKeepTakenClaimKeysOnTheOriginalBlockOnly(t *testing.T) {
	t.Parallel()
	const operation = "840d71c8-24e5-49ba-bfe0-cb361505930a"
	const kept = "claim/" + operation + "/tester/key/shared"
	g := givenVersion{
		stored:  &record.StoredPlan{},
		changed: []string{"revised", "replacement", "pending"},
		tasks: []record.PlanTask{
			{Task: "kept", BlockID: "block-kept"},
			{Task: "revised", BlockID: "block-revised"},
			{Task: "replacement", BlockID: "block-new"},
			{Task: "pending", BlockID: "block-pending"},
		},
		steps: []record.PlanStep{
			{Task: "kept", Role: "tester", AgentKey: kept},
			{Task: "revised", Role: "tester", AgentKey: "shared"},
			{Task: "replacement", Role: "tester", AgentKey: "shared"},
			{Task: "pending", Role: "tester", AgentKey: "shared"},
		},
	}
	applyClaimKeys(g, []record.TaskClaim{
		{Operation: operation, State: record.TakeInTaken, Tasks: []string{"kept", "revised", "replacement"}, BlockIDs: []string{"block-kept", "block-revised", "block-removed"}},
		{Operation: "aef792e4-f85c-4e37-a741-1c37ddc25902", State: record.TakeInPending, Tasks: []string{"pending"}, BlockIDs: []string{"block-pending"}},
	})
	for i, want := range []string{kept, kept, "shared", "shared"} {
		if step := g.steps[i]; step.AgentKey != want {
			t.Errorf("agent key of %s = %q, want %q", step.Task, step.AgentKey, want)
		}
	}

	stored := &record.StoredPlan{Tasks: g.tasks[:1], Steps: map[string][]record.PlanStep{"kept": g.steps[:1]}}
	previous := heldPlan(stored, intake.HeldPlan{})
	if got := previous.Tasks[0].Steps[0].Key; got != "shared" {
		t.Errorf("authored key of the running claimed step = %q, want shared", got)
	}
}

func TestPendingClaimHoldsOnlyTheReservedBlock(t *testing.T) {
	t.Parallel()
	claims := []record.TaskClaim{
		{State: record.TakeInPending, BlockIDs: []string{"pending"}},
		{State: record.TakeInTaken, BlockIDs: []string{"taken"}},
		{State: record.TakeInRefused, BlockIDs: []string{"refused"}},
	}
	if claimedTaskMayStart(claims, "pending") {
		t.Error("the pending block can start before Dispatch settles the claim")
	}
	for _, block := range []string{"taken", "refused", "replacement"} {
		if !claimedTaskMayStart(claims, block) {
			t.Errorf("the claim incorrectly holds block %s", block)
		}
	}
}
