package question

import (
	"fmt"
	"strings"
	"testing"
)

const (
	rosterFirst  = "/api/v2/agents?limit=200&offset=0"
	rosterSecond = "/api/v2/agents?limit=200&offset=200"
	heldIssue    = `{"key":"FERRY-7","title":"Ferry timetable for winter","status":"in_progress","priority":1,"labels":[],"blocked_by":[],"created_at":"2026-11-01T09:00:00Z",` +
		`"claim":{"actor":{"kind":"session","id":"s-x"},"at":"2026-12-30T09:00:00Z"}}`
)

func agentsPage(total int, ids ...string) string {
	rows := make([]string, len(ids))
	for at, id := range ids {
		rows[at] = fmt.Sprintf(`{"session_id":%q,"title":"Agent %s","state":"live","last_seen":1767171600000}`, id, id)
	}
	return fmt.Sprintf(`{"items":[%s],"total":%d}`, strings.Join(rows, ","), total)
}

func sessions(from, count int) []string {
	ids := make([]string, count)
	for at := range ids {
		ids[at] = fmt.Sprintf("s-%03d", from+at)
	}
	return ids
}

func rosterRun(first, second []string) *fakeRun {
	run := ferryRun("The [Agent s-x](1) works on FERRY-7.")
	run.reads["/api/v2/issues/FERRY-7"] = heldIssue
	run.yes = map[string]bool{aspectWork: true}
	run.inTurn = map[string][]string{rosterFirst: first, rosterSecond: second}
	return run
}

func TestASessionThatEndsBetweenTwoPagesOfTheRosterLeavesNoLiveSessionGone(t *testing.T) {
	withA := append([]string{"s-a"}, sessions(1, 199)...)
	withoutA := append(sessions(1, 199), "s-x")
	run := rosterRun(
		[]string{agentsPage(201, withA...), agentsPage(200, withoutA...)},
		[]string{agentsPage(200)},
	)
	ask(t, run, "what is the agent doing on FERRY-7")
	facts := factsOf(run)
	if strings.Contains(facts, "s-x holds the claim of FERRY-7, but it is gone") {
		t.Errorf("the live session s-x, moved up a page while the roster was read, is said to be gone:\n%s", facts)
	}
	if !strings.Contains(facts, `The agent session "Agent s-x" (s-x) is live`) {
		t.Errorf("the roster read again does not hold the live session s-x:\n%s", facts)
	}
	if strings.Contains(facts, `(s-a) is live`) {
		t.Errorf("the session s-a, which ended, is given from the pass that missed s-x:\n%s", facts)
	}
}

func TestARosterThatMovesOnEveryPassIsSaidToBeUnreadAndNoSessionGone(t *testing.T) {
	var first, second []string
	for pass := range 3 {
		first = append(first, agentsPage(201+pass, sessions(pass, 200)...))
		second = append(second, agentsPage(200+pass))
	}
	run := rosterRun(first, second)
	ask(t, run, "what is the agent doing on FERRY-7")
	facts := factsOf(run)
	if strings.Contains(facts, "but it is gone") {
		t.Errorf("a roster that was never read whole calls a session gone:\n%s", facts)
	}
	if !strings.Contains(facts, "Dispatch could not read the whole agent roster") {
		t.Errorf("a roster never read whole is not said to be so:\n%s", facts)
	}
	reads := 0
	for _, path := range run.steps {
		if strings.HasPrefix(path, "/api/v2/agents?") {
			reads++
		}
	}
	if reads != 6 {
		t.Errorf("the roster was read %d times, want 3 passes of 2 pages", reads)
	}
}

func TestASessionMissingFromAWholeRosterIsGone(t *testing.T) {
	run := rosterRun([]string{agentsPage(2, "s-001", "s-002")}, nil)
	ask(t, run, "what is the agent doing on FERRY-7")
	if facts := factsOf(run); !strings.Contains(facts, "s-x holds the claim of FERRY-7, but it is gone") {
		t.Errorf("a session missing from a roster read whole is not said to be gone:\n%s", facts)
	}
}

func TestAPersonMissingFromThePeopleIsOnlyUnnamed(t *testing.T) {
	run := meRun("[FERRY-7](1) is yours.")
	run.reads["/api/v2/users?limit=200&offset=0"] = `{"items":[{"login":"ben@example.com","name":"Ben Example"}],"total":2}`
	ask(t, run, "what is assigned to me")
	facts := factsOf(run)
	if !strings.Contains(facts, "The person asking is ana@example.com.") {
		t.Errorf("the person asking, whom the people list missed, is not named by login:\n%s", facts)
	}
	for _, wrong := range []string{"not a person", "no person", "unknown person", "not in Dispatch", "could not read who is asking"} {
		if strings.Contains(facts, wrong) {
			t.Errorf("a person the people list missed is said to be %q:\n%s", wrong, facts)
		}
	}
}
