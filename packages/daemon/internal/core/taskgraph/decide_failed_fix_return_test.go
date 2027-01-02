package taskgraph

import (
	"testing"
)

// TestAFailedCIFixRetriesTheImplementationNotTheTester builds the decision input for a round whose
// CI fix reported a failure against itself while a checker of the same round passed. The repair
// belongs to the implementation that the fix carries, so Decide returns that work at the fix and
// leaves the checker alone. The round names the fix as its failed input, so a reader that returns
// round members which are not the failed input would schedule the checker by mistake.
func TestAFailedCIFixRetriesTheImplementationNotTheTester(t *testing.T) {
	t.Parallel()
	issue := Issue{Runnable: true, Admitted: true, Selected: true, TeamRun: "holder",
		Slots: []Slot{
			{Key: "work", Attempt: "fix", TeamRun: "holder"},
			{Key: "test", Attempt: "tester", TeamRun: "holder"},
		},
		FailureRounds: []FailureRound{{ID: "round", Members: []string{"fix", "tester"},
			Failed: []string{"fix"}, Reports: []string{"fix-report", "tester-report"}}},
		FailureAttempts: map[string]FailureAttempt{
			"fix":    {Current: true, Receipt: "fix-report", Decision: "fail", Failed: []string{"fix"}},
			"tester": {Current: true, Receipt: "tester-report", Decision: "pass"},
		},
	}
	got := Decide(issue)
	returnedWork, scheduledTester := false, false
	for _, action := range got {
		if action.Kind == Return && action.Task == "work" && action.Attempt == "fix" &&
			action.Retry != nil && action.Retry.Round == "round" {
			returnedWork = true
		}
		if action.Task == "test" {
			scheduledTester = true
		}
	}
	if len(got) != 1 || !returnedWork || scheduledTester {
		t.Fatalf("after the failed fix the decisions = %+v, want the tester not scheduled and the implementation returned at the fix", got)
	}
}
