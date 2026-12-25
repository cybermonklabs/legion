package metrics

import "testing"

func TestAnAskCountsOnlyForTheIssueItWasOpenedOn(t *testing.T) {
	root := newIssue("INFRA-1").
		worked("architect", hour(0)).
		worked("planner", hour(1)).
		closedAt(hour(6))
	asked := newIssue("INFRA-2").under("INFRA-1").
		worked("implementer", hour(0)).
		closedAt(hour(6)).
		asked(hour(2), hour(4))
	sibling := newIssue("INFRA-3").under("INFRA-1").
		worked("implementer", hour(0)).
		closedAt(hour(6))

	phase := windowOf(fixture(hour(-24), hour(24), root, asked, sibling), ScopeAll).phaseTime(t)

	var person float64
	for _, bar := range phase.Bars {
		person += bar.Segments.WaitingOnPerson
	}
	if person != 2 {
		t.Errorf("waiting on a person over every bar = %g h, want 2: one ask stood on a person's turn for two hours, on INFRA-2 alone, and an ask counts for the issue it was opened on",
			person)
	}
}

func TestAReAdmissionDoesNotReopenTheDesignPhase(t *testing.T) {
	issue := newIssue("INFRA-1").
		worked("architect", hour(0)).
		worked("planner", hour(1)).
		worked("implementer", hour(2)).
		closedAt(hour(7)).
		statusAt(hour(0), "in_progress").
		statusAt(hour(3), "backlog").
		statusAt(hour(5), "in_progress").
		statusAt(hour(7), "done")

	w := windowOf(fixture(hour(-24), hour(24), issue), ScopeAll)

	if got := barOf(t, w, "architect").Hours; got != 1 {
		t.Errorf("the architect bar = %g h, want 1: design runs from the architect's first event to the first planner event, and the re-admission at hour 5 reopens nothing",
			got)
	}
	if got := barOf(t, w, "implementer").Hours; got != 3 {
		t.Errorf("the implementer bar = %g h, want 3: hours 2-3 and the two after the park", got)
	}
}
