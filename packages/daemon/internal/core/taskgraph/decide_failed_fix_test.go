package taskgraph

import (
	"reflect"
	"slices"
	"testing"
)

// TestAFailedCIFixRetriesTheImplementationNotTheTester has the CI fix of work report its own failure, naming no
// other task, while the round's tester still runs. The fix attests nothing, so its report fails the fix itself,
// the attempt that work's slot holds. The decision waits for the tester; once the tester passes, it returns work
// at the fix with the fix's report as its one finding, and schedules nothing for the tester.
func TestAFailedCIFixRetriesTheImplementationNotTheTester(t *testing.T) {
	t.Parallel()
	issue := Issue{Runnable: true, Admitted: true, Selected: true, TeamRun: "holder",
		Slots: []Slot{
			{Key: "work", Role: "implementer", TeamRun: "holder", Attempt: "fix"},
			{Key: "test", Role: "tester", TeamRun: "holder", Attempt: "tester"},
		},
		FailureRounds: []FailureRound{{ID: "build-round", Members: []string{"fix", "work", "tester"},
			Failed: []string{"fix", "work"}, Reports: []string{"fix-report", "work-report"}}},
		FailureAttempts: map[string]FailureAttempt{
			"work":   {Receipt: "work-report", Decision: "pass", Selected: "fix"},
			"fix":    {Current: true, Receipt: "fix-report", Decision: "fail", Selected: "fix", Failed: []string{"fix"}},
			"tester": {Current: true, Selected: "tester"},
		},
		CIFailures: map[string][]string{"work": {"build"}},
	}
	if got := Decide(issue); len(got) != 0 {
		t.Fatalf("decisions before the round's running tester reported the failed fix = %+v, want none", got)
	}
	issue.FailureAttempts["tester"] = FailureAttempt{Current: true, Receipt: "test-report", Decision: "pass", Selected: "tester"}
	issue.FailureRounds[0].Reports = append(issue.FailureRounds[0].Reports, "test-report")
	got := Decide(issue)
	if slices.ContainsFunc(got, func(action Action) bool { return action.Task == "test" }) {
		t.Fatalf("after the failed fix the decisions = %+v, want the tester not scheduled and the implementation returned at the fix", got)
	}
	want := []Action{{Kind: Return, Task: "work", Attempt: "fix", Retry: &Retry{Round: "build-round", Findings: []string{"fix-report"}}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("after the failed fix the decisions = %+v, want %+v, the return of the implementation with the fix's own report", got, want)
	}
}
