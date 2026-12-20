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

// twoRoleKeyIssue is roundKey with a plan of three tasks in which key k names agent tester on
// a's tester step and b's reviewer step. The stored runs this fixture writes share tester's claim.
// a stands at its reviewer step, of agent reviewer, b is done after its review, each on its own
// branch, and c needs both and waits. k's agent runs no step now.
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
	at, hold := issuePhaseOfTasks(walksOf(roundKey, stored))
	issue := record.Issue{Key: roundKey, Project: "legion", Phase: at, Hold: hold, Generation: 1}
	issue.Running = record.RunningOf(record.PhaseCopy{Phase: at, Hold: hold}, true, []pods.RunningRow{{Task: "a", Kind: record.PlaceStep, Position: 3, Role: "reviewer",
		Agent: "reviewer", At: 3}})
	return issue, stored
}

// A completion that names no task, of a claim whose agent runs no step now, is judged on the task
// of the run that claim started last (completionScope, claimRunTask and record.Store.RunOfClaim).
// On twoRoleKeyIssue's plan, the stored runs of k's tester claim are a's test at tester entry 4
// and b's review at reviewer entry 1. Each role numbers entries separately. With b's review
// started after a's test, its late completion is judged on b; with b's review before a's test, on a.
//
// The fault it catches is selecting a claim's latest run by entry across roles instead of by
// start time. The control is Postgres.RunOfClaim ordering ended runs by entry desc before
// started_at desc, leaving the claim, generation and open-run predicates unchanged:
// b's later entry 1 then loses to a's older entry 4, so the late review is judged on a.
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
			for _, step := range issue.Running {
				if step.Agent == "tester" {
					t.Fatalf("%s's agent tester runs a step now: %+v", roundKey, issue.Running)
				}
			}
			rows := []record.PhaseRow{
				{Issue: roundKey, Role: claim.RoleTester, StepTask: "a", StepPlace: 2, Entry: 4, EntryRaisedAt: tc.testedAt, Claim: tester},
				{Issue: roundKey, Role: claim.RoleReviewer, StepTask: "b", StepPlace: 3, Entry: 1, EntryRaisedAt: tc.reviewed, Claim: tester},
			}
			e := New(taskRecordsAt(t, issue, stored, rows), Config{}, slog.New(slog.DiscardHandler), testCore)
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
