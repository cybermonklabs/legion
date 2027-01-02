package daemon

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
)

func TestThePlanAgentsOfAnIssueNameTheSlotOfEachOpenTaskItsOwnTeamRuns(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	w := &workflowRuntime{bootStore: st}
	digest := func(key string) claim.Agent {
		sum := sha256.Sum256([]byte(key))
		return claim.Agent(fmt.Sprintf("task-%x", sum[:12]))
	}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION"}
	task := func(key, role, agent string, change func(*dispatch.WorkflowTaskSlot, *dispatch.WorkflowAttempt)) {
		slot := dispatch.WorkflowTaskSlot{ID: key, Key: key, Role: role, Attempt: "attempt-" + key}
		attempt := dispatch.WorkflowAttempt{ID: slot.Attempt, Task: key, TaskKey: key, Current: true,
			Definition: dispatch.WorkflowTask{ID: key, Role: role, Agent: agent}}
		if change != nil {
			change(&slot, &attempt)
		}
		snapshot.Tasks = append(snapshot.Tasks, slot)
		snapshot.Attempts = append(snapshot.Attempts, attempt)
	}
	closed := time.Now()
	task("plan", "planner", "", nil)
	task("work", "implementer", "builder", nil)
	task("review", "reviewer", "", nil)
	task("done", "tester", "", func(s *dispatch.WorkflowTaskSlot, _ *dispatch.WorkflowAttempt) { s.ClosedAt = &closed })
	task("dropped", "tester", "", func(s *dispatch.WorkflowTaskSlot, _ *dispatch.WorkflowAttempt) { s.Cancelled = true })
	task("reported", "tester", "", func(_ *dispatch.WorkflowTaskSlot, a *dispatch.WorkflowAttempt) { a.Report = &report.Receipt{} })
	task("elsewhere", "tester", "", func(_ *dispatch.WorkflowTaskSlot, a *dispatch.WorkflowAttempt) { a.TeamIssue = "OTHER-1" })
	task("decide", "architect", "owner", nil)
	// A task no team took yet has no attempt; the plan holds its definition.
	snapshot.Plan = &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{{ID: "check", Role: "tester"}, {ID: "fix", Role: "implementer", Agent: "builder"}}}
	snapshot.Tasks = append(snapshot.Tasks, dispatch.WorkflowTaskSlot{ID: "check", Key: "plan-1/check", Role: "tester"},
		dispatch.WorkflowTaskSlot{ID: "fix", Key: "plan-1/fix", Role: "implementer"}, dispatch.WorkflowTaskSlot{ID: "unplanned", Key: "plan-1/unplanned"})

	w.expectPlanAgents(snapshot, nil)
	agents, err := st.PlanAgents(ctx, "legion", custodyTestIssue)
	if err != nil {
		t.Fatal(err)
	}
	want := map[claim.Agent]claim.Role{digest("plan"): claim.RolePlanner, "builder": claim.RoleImplementer, digest("review"): claim.RoleReviewer,
		digest("plan-1/check"): claim.RoleTester}
	if !maps.Equal(agents, want) {
		t.Fatalf("the plan agents of %s are %v, want the slots of its open tasks of its own team %v", custodyTestIssue, agents, want)
	}

	for i := range snapshot.Tasks {
		snapshot.Tasks[i].ClosedAt = &closed
	}
	w.expectPlanAgents(snapshot, nil)
	if agents, err = st.PlanAgents(ctx, "legion", custodyTestIssue); err != nil || len(agents) != 0 {
		t.Fatalf("once every task closed the plan agents are %v (%v), want none", agents, err)
	}
}
