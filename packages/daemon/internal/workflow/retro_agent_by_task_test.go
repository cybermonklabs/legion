package workflow

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The retro after a close is done by the agent of the retro of the run's merging task
// (retroAgent): where claims go by task (a plan of several tasks), the claim that task's retro
// row names where its retro started, else the claim the plan names for that task's last
// implementation step, and the owner's claim, the issue's own architect (record.OwnerClaim), where
// it has none (dispatch://INFRA-3570/spec, "The retro and the merge": where the task has no
// implementation step, the owner of the task does it); never the claim the implementer's row now
// names, which is the agent of whichever task's implementer entered last. On LEGION-208's plan of
// tasks a and c, c needing a and so holding the retro, a's implementation runs on implementer-2,
// whose entry came last: the close keeps the implementer, the agent of c's implementation, whether
// c's retro started or not, and the architect of LEGION-208 where c has no implementation step,
// whether its retro started on that claim or not. A plan of one task and a run with no plan rows
// keep the claim the implementer's row now names, as before.
//
// The fault it catches is the retro's agent read off the implementer's row now (its control:
// retroRowOf's `if !record.ClaimsByTask(rs.plan) {` read as `if true {`, under which the close
// keeps implementer-2 in each case of the plan of several tasks), and the retro of a task with no
// implementation step given to the implementer's own claim, A's implementer in the spec's example
// plan, which never worked that task (its control: stepToken's
// `if place.Kind == record.PlaceRetro && ownersRetro(w) {` read as `if false {`, under which the
// close keeps the implementer's own claim where c has no implementation step and its retro has not
// started).
func TestTheRetroAfterACloseKeepsItsMergingTasksOwnImplementer(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: "LEGION-208", Project: "legion", Phase: phase.Accepting, Generation: 2}
	token := func(name claim.Agent) claim.Token {
		t.Helper()
		token, err := claim.AgentToken(issue.Project, issue.Key, name)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	row := func(task string, place int, entry int64, agent claim.Agent) record.PhaseRow {
		return record.PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, Claim: token(agent), StepTask: task, StepPlace: place, Entry: entry}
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
			[]record.PhaseRow{row("c", 1, 1, "implementer"), row("a", 1, 2, "implementer-2")}, token("implementer")},
		{"another task's implementer entered after the merging task's retro started", implements,
			[]record.PhaseRow{row("c", 1, 1, "implementer"), row("c", 0, 2, "implementer"), row("a", 1, 3, "implementer-2")}, token("implementer")},
		{"the merging task has no implementation step", reviewsAlone,
			[]record.PhaseRow{row("a", 1, 2, "implementer-2")}, owner},
		{"the merging task has no implementation step and its retro started on the owner's claim", reviewsAlone,
			[]record.PhaseRow{row("a", 1, 2, "implementer-2"), {Issue: issue.Key, Role: claim.RoleImplementer, Claim: owner, StepTask: "c", StepPlace: 0, Entry: 3}}, owner},
		{"a plan of one task", one, []record.PhaseRow{row("c", 1, 3, "implementer-2")}, token("implementer-2")},
		{"a run with no plan rows", nil, []record.PhaseRow{row(defaultTask, 3, 3, "implementer-2")}, token("implementer-2")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stood := retroStood(issue, issue.Generation)
			rs := noPlanScope(stood)
			if tc.stored != nil {
				var err error
				if rs, err = mergingScopeOn(stood, tc.stored); err != nil {
					t.Fatal(err)
				}
			}
			e := &Engine{store: phaseRowsStore{rows: tc.rows}}
			got, err := e.retroAgent(context.Background(), nil, issue, rs, claim.RoleImplementer)
			if err != nil {
				t.Fatalf("retroAgent: %v", err)
			}
			if got != tc.want {
				t.Errorf("the retro after the close of %s keeps %s, want %s", issue.Key, got, tc.want)
			}
		})
	}
}
