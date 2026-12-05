package workflow

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// twoRoleKeyIssue is roundKey with a plan of three tasks in which the key k is one agent, tester,
// on two roles' steps (record.NameAgents gives a key's steps one name, so one claim): a's tester's
// step and b's reviewer's step. a stands at its reviewer's step, of the agent reviewer, b is done
// after its review, each on a branch of its own, and c needs both and waits, so claims go by task.
// k's agent runs no step now.
func twoRoleKeyIssue(t *testing.T) (record.Issue, *record.StoredPlan) {
	t.Helper()
	a, b := roundSteps("a", 1), roundSteps("b", 2)
	a[1].AgentKey, a[1].Agent = "k", "tester"
	b[2].AgentKey, b[2].Agent = "k", "tester"
	stored := &record.StoredPlan{
		Tasks: []record.PlanTask{
			{Task: "a", State: record.TaskRunning, Place: stepPlace(3), Branch: "legion/" + roundKey + ".a"},
			{Task: "b", State: record.TaskDone, Place: stepPlace(3), Branch: "legion/" + roundKey + ".b"},
			{Task: "c", Needs: []string{"a", "b"}, State: record.TaskWaiting},
		},
		Steps: map[string][]record.PlanStep{"a": a, "b": b, "c": roundSteps("c", 3)},
	}
	walks, err := walksOf(roundKey, stored)
	if err != nil {
		t.Fatal(err)
	}
	at, hold := issuePhaseOfTasks(walks)
	issue := record.Issue{Key: roundKey, Project: "legion", Phase: at, Hold: hold, Generation: 1, ClaimsByTask: true}
	issue.Running = record.RunningOf(issue, true, []pods.RunningRow{{Task: "a", Kind: record.PlaceStep, Position: 3, Role: "reviewer",
		Agent: "reviewer", At: 3, ByTask: true}})
	return issue, stored
}

// A completion that names no task, of a claim whose agent runs no step now, is judged on the task
// of the step that claim ran last (completionScope), the row of the claim raised last, as the
// completion route reads its task (record.LatestStepTask): by the moment each row's entry was
// raised, then by its entry. On twoRoleKeyIssue's plan the claim of k's agent, tester, holds a's
// tester's row at tester entry 4 and b's reviewer's row at reviewer entry 1, since each role numbers
// its entries apart. With b's review raised after a's test, its late completion is judged on b;
// with b's review raised before a's test, on a.
//
// The fault it catches is the claim's latest row read by its entry alone, across the claim's two
// roles (its control: completionScope's `(latest == nil || row.RaisedAfter(*latest))` read as
// `(latest == nil || row.Entry > latest.Entry)`, the rule before, under which the completion after
// b's review is judged on a).
func TestALateCompletionOfAKeyOfTwoRolesIsJudgedOnTheStepItRanLast(t *testing.T) {
	t.Parallel()
	tester, err := claim.AgentToken("legion", roundKey, "tester")
	if err != nil {
		t.Fatal(err)
	}
	earlier := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	later := earlier.Add(time.Hour)
	for _, tc := range []struct {
		name               string
		testedAt, reviewed time.Time
		task               string
	}{
		{"b's review raised after a's test", earlier, later, "b"},
		{"b's review raised before a's test", later, earlier, "a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			issue, stored := twoRoleKeyIssue(t)
			if _, runs := issue.StepOfAgent("tester"); runs {
				t.Fatalf("%s's agent tester runs a step now: %+v", roundKey, issue.Running)
			}
			rows := []record.PhaseRow{
				{Issue: roundKey, Role: claim.RoleTester, StepTask: "a", StepPlace: 2, Entry: 4, EntryRaisedAt: tc.testedAt, Claim: tester},
				{Issue: roundKey, Role: claim.RoleReviewer, StepTask: "b", StepPlace: 3, Entry: 1, EntryRaisedAt: tc.reviewed, Claim: tester},
			}
			e := New(taskRecords{issue: &issue, plan: stored, rows: rows}, Config{}, slog.New(slog.DiscardHandler))
			s, ok, err := e.completionScope(context.Background(), nil, issue, intake.HandoffComplete{Issue: roundKey, Role: claim.RoleReviewer,
				Claim: tester})
			if err != nil {
				t.Fatalf("completionScope: %v", err)
			}
			if !ok || s.Task() != tc.task {
				t.Errorf("a completion of tester naming no task is judged on task %q (ok %t), want %s, the task of the step it ran last",
					s.Task(), ok, tc.task)
			}
		})
	}
}
