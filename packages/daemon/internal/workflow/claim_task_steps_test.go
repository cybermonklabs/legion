package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The step whose worker a ready gives its task, and the silence repair weighs, is the step of the
// task the claim's work names (claimsOpenStep: the entry the claims record holds it was given, whose
// phases row runs that step), never the first step of its role. Tasks a and b each stand at their
// implementer's step with the names record.NameAgents gives them, a's agent named for the role and
// b's with no name, so both run on the role's own claim: the claim given b's entry reaches b's
// step, the one given a's entry a's, and one given no entry no step of a plan of several. Of a
// plan of one task the claim reaches its one task's step, and of a run with no plan rows its one
// step.
//
// The fault it catches is the step read by the role alone (its control: claimsOpenStep answering
// the first open step of role in task id order, the readyStep of a plan of one task, under which
// the claim given b's entry reaches a's step and the claim given none reaches a's too).
func TestTheReadyOfAClaimReachesTheStepOfTheTaskItsWorkNames(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	implementer := claim.RoleImplementer
	own, err := claim.NewToken("legion", key, implementer)
	if err != nil {
		t.Fatal(err)
	}
	stepRow := func(task string, agent claim.Agent) pods.RunningRow {
		return pods.RunningRow{Task: task, Kind: record.PlaceStep, Position: 1, Role: string(implementer), Agent: string(agent), At: 1}
	}
	issueOf := func(rows ...pods.RunningRow) record.Issue {
		issue := record.Issue{Key: key, Phase: phase.Implementing, Generation: 1}
		issue.Running = record.RunningOf(issue, true, rows)
		return issue
	}
	both := issueOf(stepRow("a", "implementer"), stepRow("b", ""))
	two := &record.StoredPlan{Tasks: []record.PlanTask{{Task: "a", State: record.TaskRunning}, {Task: "b", State: record.TaskRunning}}}
	rows := []record.PhaseRow{{Role: implementer, Entry: 1, StepTask: "a", StepPlace: 1}, {Role: implementer, Entry: 2, StepTask: "b", StepPlace: 1}}
	given := func(entry int64) record.RoleRun { return record.RoleRun{Claim: &record.RoleClaim{GivenEntry: entry}} }
	bare := record.Issue{Key: key, Phase: phase.Implementing, Generation: 1}
	bare.Running = record.RunningOf(bare, false, nil)
	for _, tc := range []struct {
		name   string
		issue  record.Issue
		stored *record.StoredPlan
		run    record.RoleRun
		want   string
	}{
		{"the claim given b's entry", both, two, given(2), "b"},
		{"the claim given a's entry", both, two, given(1), "a"},
		{"the claim given no entry, of a plan of several", both, two, given(0), ""},
		{"a plan of one task", issueOf(stepRow("a", "implementer")), &record.StoredPlan{Tasks: []record.PlanTask{{Task: "a", State: record.TaskRunning}}},
			given(0), "a"},
		{"a run with no plan rows", bare, nil, given(0), bare.Running[0].Task},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			step, ok := claimsOpenStep(tc.issue, tc.stored, rows, implementer, own, tc.run)
			if got := map[bool]string{true: step.Task}[ok]; got != tc.want {
				t.Fatalf("the ready of the implementer's claim given entry %d reaches the step of task %q (found %t), want %q",
					tc.run.Claim.GivenEntry, got, ok, tc.want)
			}
		})
	}
}

// A re-admitted tree's promotion starts each step that takes work on the scope of that step's own
// task, and the slot repair sends an owed entry on the scope of the task of that entry's row
// (PromotedScope over record.ClaimTaskOf): tasks a and b each stand at their implementer's step with
// the names record.NameAgents gives them, both on the role's own claim, and the promotion of b's
// step, which names b, and the send of the entry of b's row are each read on b, never on a, the
// first step of the role.
//
// The fault it catches is the promotion's scope read by its role alone (its control: PromotedScope
// reading the first open step of the role in task id order, under which both rows read a).
func TestAPromotionAndAnOwedEntryAreReadOnTheTaskTheyName(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{""}, state: record.TaskRunning, place: stepPlace(1)})
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Entry: 1, StepTask: "a", StepPlace: 1, EntryRaisedAt: stepClock})
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Entry: 2, StepTask: "b", StepPlace: 1, EntryRaisedAt: stepClock})
	for _, tc := range []struct {
		name string
		work record.ClaimWork
	}{
		{"the promotion of b's step", record.ClaimWork{Role: claim.RoleImplementer, Task: "b"}},
		{"the send of the entry of b's row", record.ClaimWork{Role: claim.RoleImplementer, Entry: 2}},
	} {
		onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			s, ok, err := engine.PromotedScope(ctx, tx, issue, tc.work)
			if err == nil && (!ok || s.Task() != "b") {
				t.Errorf("%s is read on task %q (found %t), want b", tc.name, s.Task(), ok)
			}
			return err
		})
	}
}
