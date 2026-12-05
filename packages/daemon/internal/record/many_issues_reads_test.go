package record

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// PhasesOf and PlansOf read the phases rows and the plans of many issues, each in one statement
// whatever the number of issues, and answer each issue what its own read answers (Phases, Plan at
// the issue's generation). LEGION-208 and LEGION-209 each hold two versions of a plan of two tasks
// at their generation and rows of two roles, the implementer's on two steps; LEGION-210 holds a
// plan of an older generation and no phases row, so it has no entry in either answer; LEGION-211
// holds a plan at its generation whose one task was deleted, which both reads answer as a plan of
// no task. No issues reads nothing, in no statement.
//
// The faults it catches are a read of one issue's rows or plan per issue (the count of
// statements), a plan read at another version or generation than Plan reads, and a task or a step
// the one statement drops or misplaces (each answer beside its own read).
func TestPhasesOfAndPlansOfAnswerEachIssueAsItsOwnReadInOneStatement(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	issues := []Issue{issueFixture("LEGION-208"), issueFixture("LEGION-209"), issueFixture("LEGION-210"), issueFixture("LEGION-211")}
	inTx(t, st, func(tx pgx.Tx) {
		for _, issue := range issues {
			must(t, records.PutIssue(ctx, tx, issue))
		}
		for _, issue := range issues[:2] {
			v, tasks, steps := ownersPlan(issue.Key, issue.Generation, 1, planOwner, planGivenAt)
			putPlan(t, tx, v, tasks, steps)
			v, tasks, steps = ownersPlan(issue.Key, issue.Generation, 2, planOwner, planGivenAt)
			tasks = append(tasks, PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: "b", PlanVersion: 2, BlockText: "Test the widget.",
				State: TaskWaiting})
			steps = append(steps, PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: "b", Position: 1, Role: "tester", Type: "testing",
				Agent: "tester-2"})
			putPlan(t, tx, v, tasks, steps)
			for _, row := range []PhaseRow{
				{Issue: issue.Key, Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1, Entry: 1, EntryTask: "implement a"},
				{Issue: issue.Key, Role: claim.RoleImplementer, StepTask: "a", StepPlace: 3, Entry: 3, Claim: "legion-legion-legion-208-implementer-2"},
				{Issue: issue.Key, Role: claim.RoleReviewer, StepTask: "a", StepPlace: 2, Entry: 2, Summary: "reviewed"},
			} {
				must(t, records.PutPhase(ctx, tx, row))
			}
		}
		older, tasks, steps := ownersPlan(issues[2].Key, issues[2].Generation-1, 1, planOwner, planGivenAt)
		putPlan(t, tx, older, tasks, steps)
		emptied, tasks, steps := ownersPlan(issues[3].Key, issues[3].Generation, 1, planOwner, planGivenAt)
		putPlan(t, tx, emptied, tasks, steps)
		must(t, records.DeleteTasks(ctx, tx, issues[3].Key, issues[3].Generation, []string{"a"}))
	})
	inTx(t, st, func(tx pgx.Tx) {
		keys := []string{issues[0].Key, issues[1].Key, issues[2].Key, issues[3].Key}
		counting := &queryCountingTx{Tx: tx}
		phases, err := records.PhasesOf(ctx, counting, keys)
		must(t, err)
		if counting.statements != 1 {
			t.Fatalf("PhasesOf of %d issues asked %d statements, want one", len(keys), counting.statements)
		}
		counting = &queryCountingTx{Tx: tx}
		plans, err := records.PlansOf(ctx, counting, keys)
		must(t, err)
		if counting.statements != 1 {
			t.Fatalf("PlansOf of %d issues asked %d statements, want one", len(keys), counting.statements)
		}
		for _, issue := range issues {
			own, err := records.Phases(ctx, tx, issue.Key)
			must(t, err)
			if bulk, listed := phases[issue.Key]; len(own) == 0 && listed || len(own) > 0 && !reflect.DeepEqual(bulk, own) {
				t.Errorf("PhasesOf answers %s %#v (listed %t), and Phases answers %#v", issue.Key, bulk, listed, own)
			}
			stored := readPlan(t, tx, issue.Key, issue.Generation)
			if bulk, listed := plans[issue.Key]; stored == nil && listed || stored != nil && !reflect.DeepEqual(bulk, stored) {
				t.Errorf("PlansOf answers %s %+v (listed %t), and Plan at generation %d answers %+v", issue.Key, bulk, listed, issue.Generation, stored)
			}
		}
		if len(plans[issues[0].Key].Tasks) != 2 || len(phases[issues[0].Key]) != 3 {
			t.Fatalf("PlansOf and PhasesOf answer %s %+v and %+v, want its two tasks and its three rows: the case's premise", issues[0].Key,
				plans[issues[0].Key], phases[issues[0].Key])
		}
		if emptied, listed := plans[issues[3].Key]; !listed || emptied == nil || len(emptied.Tasks) != 0 {
			t.Fatalf("PlansOf answers %s %+v (listed %t), want its plan of no task: the case's premise", issues[3].Key, emptied, listed)
		}
		counting = &queryCountingTx{Tx: tx}
		nonePhases, err := records.PhasesOf(ctx, counting, nil)
		must(t, err)
		nonePlans, err := records.PlansOf(ctx, counting, nil)
		must(t, err)
		if len(nonePhases) != 0 || len(nonePlans) != 0 || counting.statements != 0 {
			t.Fatalf("PhasesOf and PlansOf of no issue = %+v and %+v in %d statements, want nothing in none", nonePhases, nonePlans, counting.statements)
		}
	})
}

// The worker of a step whose own row does not stand yet is the claim the step's entry will name
// (StepWorkerAt over PlaceClaim), whether no row of the role stands for the step (NoRowOfTheStep)
// or the role's row of no step does (RowOfNoStep: a row a new generation cleared, which keeps the
// claim it named). The task's steps are `implementer reviewer implementer`, the third step's agent
// implementer-2: its third step and its retro, which the agent of its last step of the type
// implementation runs, are implementer-2's, and its first step is the implementer's own, whatever
// claim the cleared row kept.
//
// The fault it catches is a row of no step read as the step's own row (its control: StepWorkerAt
// reading WorkerClaimOfRow for RowOfNoStep, under which the cleared row's cases name the role's own
// token at the third step and implementer-2 at the first).
func TestTheWorkerOfAStepBeforeItsRowStandsIsTheClaimItsEntryWillName(t *testing.T) {
	t.Parallel()
	const project, issue = "legion", "INFRA-12"
	token := func(agent claim.Agent) claim.Token {
		t.Helper()
		got, err := claim.AgentToken(project, issue, agent)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	own, second := token("implementer"), token("implementer-2")
	steps := []PlanStep{
		{Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
		{Task: "a", Position: 2, Role: "reviewer", Type: "review", Agent: "reviewer"},
		{Task: "a", Position: 3, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
	}
	cleared := func(kept claim.Token) PhaseRow {
		return PhaseRow{Issue: issue, Role: claim.RoleImplementer, Claim: kept, Entry: 4}
	}
	for _, tc := range []struct {
		name  string
		row   PhaseRow
		found RowFound
		at    TaskPlace
		want  claim.Token
	}{
		{"no row of a numbered agent's step", PhaseRow{Role: claim.RoleImplementer, StepTask: "a", StepPlace: 3}, NoRowOfTheStep,
			TaskPlace{Kind: PlaceStep, Position: 3}, second},
		{"no row of the retro after a numbered agent's step", PhaseRow{Role: claim.RoleImplementer, StepTask: "a"}, NoRowOfTheStep,
			TaskPlace{Kind: PlaceRetro}, second},
		{"a cleared row of the role's own claim beside a numbered agent's step", cleared(""), RowOfNoStep,
			TaskPlace{Kind: PlaceStep, Position: 3}, second},
		{"a cleared row of a numbered agent's claim beside the role's own step", cleared(second), RowOfNoStep,
			TaskPlace{Kind: PlaceStep, Position: 1}, own},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := StepWorkerAt(project, issue, claim.RoleImplementer, tc.row, tc.found, tc.at, steps)
			if err != nil || got != tc.want {
				t.Fatalf("StepWorkerAt(%+v, found %d, at %+v) = %q, %v; want %q, the claim the step's entry will name", tc.row, tc.found, tc.at, got, err, tc.want)
			}
		})
	}
}
