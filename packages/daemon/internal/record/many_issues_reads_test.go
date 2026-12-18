package record_test

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	. "github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// PhasesOf and PlansOf read the phases rows and the plans of many issues, each in one statement
// whatever the number of issues, and answer each issue what its own read answers (Phases, Plan at
// the issue's generation). LEGION-208 and LEGION-209 each hold two versions of a plan of two tasks
// at their generation and rows of two roles, the implementer's on two steps; LEGION-210 holds a
// plan of an older generation and no phases row, so it has no entry in either answer; LEGION-211
// holds a plan at its generation whose one task was deleted, which both reads answer as a plan of
// no task; LEGION-212 holds a plan at its generation whose run's row of run_retros marks the line
// of the retro beside the merge (MarkRunStarted with besideMerge true), which both reads
// answer as StoredPlan.RetroBesideMerge, while the other runs have no such row and walk the line
// whose retro comes before the merge. No issues reads nothing, in no statement.
//
// The faults it catches are a read of one issue's rows or plan per issue (the count of
// statements), a plan read at another version or generation than Plan reads, a task or a step
// the one statement drops or misplaces (each answer beside its own read), and a plan whose line
// PlansOf does not read as Plan reads it. The control of the last is PlansOf without its read of
// run_retros, the statement before this test held it: it answers LEGION-212's plan with
// RetroBesideMerge false where Plan answers true, and the comparison and the premise below fail.
func TestPhasesOfAndPlansOfAnswerEachIssueAsItsOwnReadInOneStatement(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	issues := []Issue{issueFixture("LEGION-208"), issueFixture("LEGION-209"), issueFixture("LEGION-210"), issueFixture("LEGION-211"),
		issueFixture("LEGION-212")}
	defined := map[string][]PlanRole{
		issues[0].Key: {planRole(issues[0].Key, issues[0].Generation, 2, "critic"), planRole(issues[0].Key, issues[0].Generation, 2, "prober")},
		issues[1].Key: {planRole(issues[1].Key, issues[1].Generation, 2, "critic")},
		issues[3].Key: {planRole(issues[3].Key, issues[3].Generation, 1, "prober")},
		issues[4].Key: {},
	}
	putRoles := func(tx pgx.Tx, issue Issue, version int) {
		t.Helper()
		written := slices.Clone(defined[issue.Key])
		slices.Reverse(written)
		must(t, records.PutPlanRoles(ctx, tx, issue.Key, issue.Generation, version, written))
	}
	inTx(t, st, func(tx pgx.Tx) {
		for _, issue := range issues {
			must(t, recordtest.WriteIssue(ctx, tx, records, issue))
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
			putRoles(tx, issue, 2)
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
		putRoles(tx, issues[3], 1)
		must(t, records.DeleteTasks(ctx, tx, issues[3].Key, issues[3].Generation, []string{"a"}))
		beside, tasks, steps := ownersPlan(issues[4].Key, issues[4].Generation, 1, planOwner, planGivenAt)
		putPlan(t, tx, beside, tasks, steps)
		must(t, records.MarkRunStarted(ctx, tx, issues[4].Key, issues[4].Generation, issues[4].Tree, planGivenAt, true))
	})
	inTx(t, st, func(tx pgx.Tx) {
		keys := []string{issues[0].Key, issues[1].Key, issues[2].Key, issues[3].Key, issues[4].Key}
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
		for key, want := range defined {
			if stored := plans[key]; stored == nil || !reflect.DeepEqual(stored.Roles, want) {
				t.Errorf("PlansOf answers %s the plan %+v, want the roles %#v", key, stored, want)
			}
		}
		if len(plans[issues[0].Key].Tasks) != 2 || len(phases[issues[0].Key]) != 3 {
			t.Fatalf("PlansOf and PhasesOf answer %s %+v and %+v, want its two tasks and its three rows: the case's premise", issues[0].Key,
				plans[issues[0].Key], phases[issues[0].Key])
		}
		if task := plans[issues[0].Key].Tasks[0]; task.Math == nil || !*task.Math {
			t.Fatalf("PlansOf lost a's true grammar: %+v", task)
		}
		if emptied, listed := plans[issues[3].Key]; !listed || emptied == nil || len(emptied.Tasks) != 0 {
			t.Fatalf("PlansOf answers %s %+v (listed %t), want its plan of no task: the case's premise", issues[3].Key, emptied, listed)
		}
		if beside, other := plans[issues[4].Key], plans[issues[0].Key]; beside == nil || !beside.RetroBesideMerge || other.RetroBesideMerge {
			t.Fatalf("PlansOf answers %s %+v and %s %+v, want the first on the line of the retro beside the merge and the second not: the case's premise",
				issues[4].Key, beside, issues[0].Key, other)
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
