package workflow

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The retro after a close keeps the immutable worker of the run's merging task (retroAgent):
// its existing retro run's claim, else the last implementation run's claim, and the issue's own
// architect (record.OwnerClaim) where the task has no implementation step. Another task's newer
// implementer entry must not change that worker. On LEGION-208's plan of tasks a and c, c needing a
// and so holding the retro, a's implementation runs on implementer-2, whose entry came last.
// The close keeps c's implementer whether c's retro started or not, and the architect where c has
// no implementation step, whether its retro started on that claim or not. The one-task case
// keeps its stored implementation worker even when its plan now names the role's own agent.
// With no plan rows, the latest stored implementer run supplies the worker.
func TestTheRetroAfterACloseKeepsItsMergingTasksOwnImplementer(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: "LEGION-208", Project: "legion", Phase: phase.Accepting, Generation: 2}
	row := func(task string, place int, entry int64, agent claim.Agent) record.PhaseRow {
		return record.PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, Claim: agentClaim(t, issue.Key, agent), StepTask: task, StepPlace: place, Entry: entry}
	}
	implementation := func(task string, agent claim.Agent) record.PlanStep {
		return record.PlanStep{Task: task, Position: 1, Role: "implementer", Type: "implementation", Agent: agent}
	}
	review := func(task string, position int) record.PlanStep {
		return record.PlanStep{Task: task, Position: position, Role: "reviewer", Type: "review", Agent: "reviewer"}
	}
	tasks := []record.PlanTask{{Task: "a"}, {Task: "c", Needs: []string{"a"}}}
	implements := &record.StoredPlan{Tasks: tasks, Steps: map[string][]record.PlanStep{
		"a": {implementation("a", "implementer-2")},
		"c": {implementation("c", "implementer"), review("c", 2)},
	}}
	reviewsAlone := &record.StoredPlan{Tasks: tasks, Steps: map[string][]record.PlanStep{
		"a": {implementation("a", "implementer-2")},
		"c": {review("c", 1)},
	}}
	one := &record.StoredPlan{Tasks: []record.PlanTask{{Task: "c"}}, Steps: map[string][]record.PlanStep{
		"c": {implementation("c", "implementer"), review("c", 2)},
	}}
	owner, err := record.OwnerClaim(issue)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		stored *record.StoredPlan
		rows   []record.PhaseRow
		want   claim.Token
	}{
		{"another task's implementer entered after the merging task's", implements,
			[]record.PhaseRow{row("c", 1, 1, "implementer"), row("a", 1, 2, "implementer-2")}, agentClaim(t, issue.Key, "implementer")},
		{"another task's implementer entered after the merging task's retro started", implements,
			[]record.PhaseRow{row("c", 1, 1, "implementer"), row("c", 0, 2, "implementer"), row("a", 1, 3, "implementer-2")}, agentClaim(t, issue.Key, "implementer")},
		{"the merging task has no implementation step", reviewsAlone,
			[]record.PhaseRow{row("a", 1, 2, "implementer-2")}, owner},
		{"the merging task has no implementation step and its retro started on the owner's claim", reviewsAlone,
			[]record.PhaseRow{row("a", 1, 2, "implementer-2"), {Issue: issue.Key, Role: claim.RoleImplementer, Claim: owner, StepTask: "c", StepPlace: 0, Entry: 3}}, owner},
		{"a plan of one task", one, []record.PhaseRow{row("c", 1, 3, "implementer-2")}, agentClaim(t, issue.Key, "implementer-2")},
		{"a run with no plan rows", nil, []record.PhaseRow{row(defaultTask, 3, 3, "implementer-2")}, agentClaim(t, issue.Key, "implementer-2")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stood := retroStood(issue, issue.Generation)
			records := taskRecordsAt(t, issue, tc.stored, tc.rows)
			rs := noPlanScope(stood)
			if tc.stored != nil {
				var err error
				if rs, err = mergingScopeOn(stood, records.plan); err != nil {
					t.Fatal(err)
				}
			}
			e := &Engine{store: records}
			_, got, err := e.retroAgent(context.Background(), nil, rs)
			if err != nil {
				t.Fatalf("retroAgent: %v", err)
			}
			if got != tc.want {
				t.Errorf("the retro after the close of %s keeps %s, want %s", issue.Key, got, tc.want)
			}
		})
	}
}
