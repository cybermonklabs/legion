package question

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

const heldIssue = `{"key":"FERRY-7","title":"Ferry timetable for winter","status":"in_progress","priority":1,"labels":[],"blocked_by":[],"created_at":"2026-11-01T09:00:00Z",` +
	`"claim":{"actor":{"kind":"session","id":"s-x"},"at":"2026-12-30T09:00:00Z"}}`

func agentRow(id string) string {
	return fmt.Sprintf(`{"session_id":%q,"title":"Agent %s","state":"live","last_seen":1767171600000}`, id, id)
}

func sessions(from, count int) []string {
	ids := make([]string, count)
	for at := range ids {
		ids[at] = fmt.Sprintf("s-%03d", from+at)
	}
	return ids
}

func rosterRun(versions ...[]string) *fakeRun {
	run := ferryRun("The [Agent s-x](1) works on FERRY-7.")
	run.reads["/api/v2/issues/FERRY-7"] = heldIssue
	run.yes = map[string]bool{aspectWork: true}
	rows := make([][]string, len(versions))
	for at, ids := range versions {
		for _, id := range ids {
			rows[at] = append(rows[at], agentRow(id))
		}
	}
	run.lists = append(run.lists, servedList("/api/v2/agents", []string{""}, rows...))
	return run
}

func TestASessionThatEndsAsAnotherStartsBetweenTwoPagesIsNotMissed(t *testing.T) {
	before := slices.Concat([]string{"s-a"}, sessions(1, 199), []string{"s-x"})
	after := slices.Concat(sessions(1, 199), []string{"s-x", "s-new"})
	run := rosterRun(before, after)
	ask(t, run, "what is the agent doing on FERRY-7")
	facts := factsOf(run)
	if strings.Contains(facts, "s-x holds the claim of FERRY-7, but it is gone") {
		t.Errorf("the live session s-x, moved up a row as s-a ended and s-new started, is said to be gone:\n%s", facts)
	}
	for _, live := range []string{"s-x", "s-new", "s-001"} {
		if !strings.Contains(facts, fmt.Sprintf(`"Agent %s" (%s) is live`, live, live)) {
			t.Errorf("the roster does not hold the live session %s:\n%s", live, facts)
		}
	}
	if strings.Contains(facts, `(s-a) is live`) {
		t.Errorf("the session s-a, which ended, is given from the reading that moved:\n%s", facts)
	}
	if strings.Contains(facts, "could not read the whole agent roster") {
		t.Errorf("a roster read whole on its second reading is said to be partial:\n%s", facts)
	}
}

func TestASessionThatEndsBetweenTwoPagesOfTheRosterLeavesNoLiveSessionGone(t *testing.T) {
	run := rosterRun(slices.Concat([]string{"s-a"}, sessions(1, 199), []string{"s-x"}), slices.Concat(sessions(1, 199), []string{"s-x"}))
	ask(t, run, "what is the agent doing on FERRY-7")
	facts := factsOf(run)
	if strings.Contains(facts, "s-x holds the claim of FERRY-7, but it is gone") {
		t.Errorf("the live session s-x, moved up a page while the roster was read, is said to be gone:\n%s", facts)
	}
	if !strings.Contains(facts, `The agent session "Agent s-x" (s-x) is live`) {
		t.Errorf("the roster read again does not hold the live session s-x:\n%s", facts)
	}
	if strings.Contains(facts, `(s-a) is live`) {
		t.Errorf("the session s-a, which ended, is given from the reading that missed s-x:\n%s", facts)
	}
}

func TestARosterThatMovesOnEveryReadingIsSaidToBeUnreadAndNoSessionGone(t *testing.T) {
	var versions [][]string
	for read := range 8 {
		versions = append(versions, sessions(read, 201))
	}
	run := rosterRun(versions...)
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
	if reads != 2*listReads {
		t.Errorf("the roster was read %d times, want %d readings of 2 pages", reads, listReads)
	}
}

func TestASessionMissingFromAWholeRosterIsGone(t *testing.T) {
	run := rosterRun([]string{"s-001", "s-002"})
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
