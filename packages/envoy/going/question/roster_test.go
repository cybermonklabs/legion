package question

import (
	"fmt"
	"maps"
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
	run.lists = append(run.lists, servedList("/api/v2/agents", []string{"sort=session_id"}, rows...))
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

const (
	claimantStates = "/api/v2/agents/states?id=s-x"
	claimantReach  = "/api/v2/issues/FERRY-7?include=reach"
	notConfirmed   = "Dispatch could not confirm whether the agent session s-x, which holds the claim of FERRY-7, still runs"
)

func reachedIssue(holder, state string) string {
	return strings.Replace(strings.TrimSuffix(heldIssue, "}"), `"id":"s-x"`, fmt.Sprintf("%q:%q", "id", holder), 1) +
		fmt.Sprintf(`,"reach":{"route_status":null,"route_holder":null,"route_status_reason":null,"holder_state":%q,"last_seen":null,"takeable_at":null}}`, state)
}

func TestAClaimantThatAHeartbeatMovesIsOnTheRosterReadInSessionOrder(t *testing.T) {
	run := rosterRun(slices.Concat([]string{"s-a"}, sessions(1, 199), []string{"s-x"}), slices.Concat([]string{"s-x"}, sessions(1, 199), []string{"s-new"}))
	ask(t, run, "what is the agent doing on FERRY-7")
	facts := factsOf(run)
	if strings.Contains(facts, "but it is gone") || strings.Contains(facts, "judges it gone") || strings.Contains(facts, notConfirmed) {
		t.Errorf("the live session s-x, which a heartbeat moved up the roster's own order, is said to be gone or unconfirmed:\n%s", facts)
	}
	if !strings.Contains(facts, `The agent session "Agent s-x" (s-x) is live`) {
		t.Errorf("the roster read in session order does not hold the live session s-x:\n%s", facts)
	}
	if slices.Contains(slices.Collect(maps.Values(run.steps)), claimantStates) {
		t.Errorf("the claimant on the roster is read alone; the reads are %v", run.steps)
	}
}

func TestAClaimantMissingFromTheRosterIsSaidOnlyWhatItsOwnReadsSay(t *testing.T) {
	noRow := `{"items":[],"total":0,"limit":100,"offset":0}`
	for _, c := range []struct {
		name     string
		reads    map[string]string
		statuses map[string]int
		want     string
		gone     bool
	}{
		{name: "no read answers", want: notConfirmed},
		{name: "its state row", reads: map[string]string{claimantStates: `{"items":[` + agentRow("s-x") + `],"total":1}`},
			want: `The agent session "Agent s-x" (s-x), which holds the claim of FERRY-7, is live`},
		{name: "no row and the issue cannot judge it", reads: map[string]string{claimantStates: noRow, claimantReach: reachedIssue("s-x", "unknown")}, want: notConfirmed},
		{name: "no row and the issue judges it unresponsive", reads: map[string]string{claimantStates: noRow, claimantReach: reachedIssue("s-x", "unresponsive")},
			want: "The agent session s-x, which holds the claim of FERRY-7, is unresponsive as Dispatch judged it when it read FERRY-7"},
		{name: "no row and the issue judges it gone", reads: map[string]string{claimantStates: noRow, claimantReach: reachedIssue("s-x", "gone")},
			want: "The agent session s-x holds the claim of FERRY-7, but Dispatch judges it gone", gone: true},
		{name: "no row and another session holds the claim now", reads: map[string]string{claimantStates: noRow, claimantReach: reachedIssue("s-y", "gone")}, want: notConfirmed},
		{name: "the state read refused", reads: map[string]string{claimantStates: noRow, claimantReach: reachedIssue("s-x", "unknown")},
			statuses: map[string]int{claimantStates: 503}, want: notConfirmed},
	} {
		t.Run(c.name, func(t *testing.T) {
			run := rosterRun([]string{"s-001", "s-002"})
			maps.Copy(run.reads, c.reads)
			run.statuses = c.statuses
			ask(t, run, "what is the agent doing on FERRY-7")
			facts := factsOf(run)
			if !strings.Contains(facts, c.want) {
				t.Errorf("want %q in the facts:\n%s", c.want, facts)
			}
			if said := strings.Contains(facts, "but it is gone") || strings.Contains(facts, "judges it gone"); said != c.gone {
				t.Errorf("the claimant is said to be gone: %t, want %t:\n%s", said, c.gone, facts)
			}
		})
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

func TestTheSessionThatHoldsTheClaimOfASubIssueIsSaidWithIt(t *testing.T) {
	const child = `{"key":"FERRY-8","title":"Winter: a landscape timetable","status":"testing","assignee":"femi@example.com",` +
		`"claim":{"actor":{"kind":"session","id":"s-tester","origin":{"session_title":"Tester of the winter timetable"}},"at":"2026-11-17T09:00:00Z"},"created_at":"2026-11-01T09:00:00Z"}`
	for _, c := range []struct {
		name   string
		roster string
	}{
		{name: "a session the roster lists", roster: `{"items":[{"session_id":"s-tester","title":"Tester of the winter timetable","state":"live","last_seen":1763467140000}],"total":1}`},
		{name: "a session the roster does not list", roster: `{"items":[],"total":0}`},
	} {
		run := ferryRun("[FERRY-8](1) is in testing.")
		run.yes = map[string]bool{aspectRecords: true, aspectWork: true, aspectChildren: true}
		run.reads["/api/v2/issues?limit=250&parent=FERRY-7"] = `{"items":[` + child + `],"total":1}`
		run.reads["/api/v2/agents?limit=200&sort=session_id"] = c.roster
		run.reads["/api/v2/agents/states?id=s-tester"] = `{"items":[{"session_id":"s-tester","title":"Tester of the winter timetable","state":"live","last_seen":1763467140000}]}`
		if _, err := Answer(t.Context(), run, Request{Words: "how is the winter side of FERRY-7 going", Issue: "FERRY-7", Path: "/issues/FERRY-7", Now: noon}); err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(factsOf(run), "\n")
		if !slices.ContainsFunc(lines, func(line string) bool { return strings.Contains(line, "s-tester") && strings.Contains(line, "FERRY-8") }) {
			t.Errorf("%s: no line gives the session s-tester together with FERRY-8, whose claim it holds:\n%.3000s", c.name, factsOf(run))
		}
		if !slices.ContainsFunc(lines, func(line string) bool {
			return strings.Contains(line, "sub-issue of FERRY-7") && strings.Contains(line, "FERRY-8") && strings.Contains(line, "Tester of the winter timetable")
		}) {
			t.Errorf("%s: the line of the sub-issue FERRY-8 does not name the session that holds its claim:\n%.3000s", c.name, factsOf(run))
		}
	}
}

func TestASessionsItemSaysItsStateWhatItHoldsWhatRoutesToItAndItsNewestWords(t *testing.T) {
	run := ferryRun("The [On-call agent of FERRY](1) watches FERRY-2.")
	run.yes = map[string]bool{aspectWork: true}
	run.reads["/api/v2/issues?limit=200&offset=0"] = `{"items":[` +
		`{"key":"FERRY-2","title":"Alert: queue latency","status":"in_progress","assignee":"eli@example.com","route":"session:s-oncall","created_at":"2026-11-01T09:00:00Z"},` +
		`{"key":"FERRY-6","title":"Alert: disk usage","status":"todo","route":"session:s-oncall","created_at":"2026-11-01T09:00:00Z"},` +
		`{"key":"FERRY-9","title":"Rotate the certificates","status":"in_progress","created_at":"2026-11-01T09:00:00Z",` +
		`"claim":{"actor":{"kind":"session","id":"s-oncall"},"at":"2026-11-17T09:00:00Z"}}],"total":3}`
	run.reads["/api/v2/agents?limit=200&sort=session_id"] = `{"items":[{"session_id":"s-oncall","title":"On-call agent of FERRY","state":"live","last_seen":1795003140000,"last_activity":"2026-11-18T11:50:00Z"}],"total":1}`
	run.reads["/api/v2/issues/FERRY-2/messages?limit=50"] = `{"items":[{"id":"m1","issue_key":"FERRY-2","author":{"kind":"session","id":"s-oncall"},"body":"Rollback done at 10:05Z.","created_at":"2026-11-18T10:06:00Z"}],"total":1}`
	run.reads["/api/v2/issues/FERRY-2/comments?limit=100"] = `{"items":[{"id":"c9","issue_key":"FERRY-2","author":{"kind":"session","id":"s-oncall"},` +
		`"body":"Watching the queue latency alert on FERRY-2. FERRY-6 is next.","created_at":"2026-11-18T11:50:00Z"}],"total":1}`
	ask(t, run, "what is on-call doing right now")
	lines := strings.Split(run.inputs[0], "\n")
	at := slices.IndexFunc(lines, func(line string) bool {
		return strings.HasPrefix(line, "[") && strings.Contains(line, `] agent session "On-call agent of FERRY" (s-oncall)`)
	})
	if at < 0 {
		t.Fatalf("no item gives the session:\n%.3000s", run.inputs[0])
	}
	for _, want := range []string{" · live, last seen 18 November, 11:59 UTC", ", last active 18 November, 11:50 UTC", " · holds the claim of FERRY-9", " · updates of FERRY-2 and FERRY-6 go to it",
		` · its newest words, a comment on FERRY-2 at 18 November, 11:50 UTC: "Watching the queue latency alert on FERRY-2. FERRY-6 is next."`} {
		if !strings.Contains(lines[at], want) {
			t.Errorf("the item of the session does not say %q:\n%s", want, lines[at])
		}
	}
}

func TestAQuestionAboutTheAgentsWorkSaysWhichSessionHoldsWhichClaimAndWhereEachRouteGoes(t *testing.T) {
	run := ferryRun("The [On-call agent of FERRY](1) watches FERRY-2.")
	run.yes = map[string]bool{aspectWork: true}
	run.reads["/api/v2/issues?limit=200&offset=0"] = `{"items":[` +
		`{"key":"FERRY-2","title":"Alert: queue latency","status":"in_progress","route":"session:s-oncall","created_at":"2026-11-01T09:00:00Z"},` +
		`{"key":"FERRY-6","title":"Alert: disk usage","status":"todo","route":"session:s-oncall","created_at":"2026-11-01T09:00:00Z"},` +
		`{"key":"FERRY-9","title":"Rotate the certificates","status":"in_progress","created_at":"2026-11-01T09:00:00Z",` +
		`"claim":{"actor":{"kind":"session","id":"s-impl"},"at":"2026-11-17T09:00:00Z"}}],"total":3}`
	run.reads["/api/v2/agents?limit=200&sort=session_id"] = `{"items":[` +
		`{"session_id":"s-impl","title":"Implementer of FERRY-9","state":"live","last_seen":1795003140000},` +
		`{"session_id":"s-oncall","title":"On-call agent of FERRY","state":"live","last_seen":1795003140000}],"total":2}`
	ask(t, run, "which agents are working now and on what")
	if want := `The claims and routes of the agent sessions: "Implementer of FERRY-9" (s-impl) holds the claim of FERRY-9; "On-call agent of FERRY" (s-oncall) holds no claim, ` +
		`and the updates of FERRY-2 and FERRY-6 go to it: say for each session the claims it holds and the issues whose updates go to it.`; !strings.Contains(factsOf(run), want) {
		t.Errorf("the facts do not say which session holds which claim and where each route goes, as %q:\n%.3000s", want, factsOf(run))
	}
}

func TestASessionTheRosterDoesNotListIsNamedByItsIDOnItsItem(t *testing.T) {
	run := rosterRun([]string{"s-001"})
	run.reads["/api/v2/issues/FERRY-7"] = strings.Replace(heldIssue, `"id":"s-x"}`, `"id":"s-x","origin":{"session_title":"Implementer of FERRY-7"}}`, 1)
	run.reads[claimantStates] = `{"items":[],"total":0,"limit":100,"offset":0}`
	run.reads[claimantReach] = reachedIssue("s-x", "gone")
	ask(t, run, "what happened to the agent on FERRY-7")
	if !slices.ContainsFunc(strings.Split(run.inputs[0], "\n"), func(line string) bool {
		return strings.HasPrefix(line, "[") && strings.Contains(line, `] agent session s-x, titled "Implementer of FERRY-7" · gone, so it no longer runs · holds the claim of FERRY-7`)
	}) {
		t.Errorf("the session that no longer runs is not named by its id on its item:\n%.3000s", run.inputs[0])
	}
}

func TestADraftThatNamesAGoneSessionOnlyByItsTitleIsWrittenAgainOnceWithItsID(t *testing.T) {
	const first, second = "The Implementer of FERRY-7 no longer runs and still holds the claim of [FERRY-7](1).",
		"The session s-x, the Implementer of FERRY-7, no longer runs and still holds the claim of [FERRY-7](1)."
	run := rosterRun([]string{"s-001"})
	run.written = []string{first, second}
	run.reads["/api/v2/issues/FERRY-7"] = strings.Replace(heldIssue, `"id":"s-x"}`, `"id":"s-x","origin":{"session_title":"Implementer of FERRY-7"}}`, 1)
	run.reads[claimantStates] = `{"items":[],"total":0,"limit":100,"offset":0}`
	run.reads[claimantReach] = reachedIssue("s-x", "gone")
	outcome := ask(t, run, "what happened to the agent on FERRY-7")
	if len(run.inputs) != 2 || !strings.Contains(run.inputs[1], "s-x") || !strings.Contains(outcome.Answer, "The session s-x, the [Implementer of FERRY-7](") {
		t.Errorf("the draft that names the gone session s-x only by its title is answered after %d drafts as %q", len(run.inputs), outcome.Answer)
	}
}

func TestAQuestionAboutTheWorkOfAnIssueReadsTheThreadsOfItsOpenSubIssues(t *testing.T) {
	const children = `{"items":[` +
		`{"key":"FERRY-8","title":"Winter: a landscape timetable","status":"testing","created_at":"2026-11-01T09:00:00Z"},` +
		`{"key":"FERRY-9","title":"Winter: the old timetable","status":"done","closed_at":"2026-11-10T09:00:00Z","created_at":"2026-11-01T09:00:00Z"}],"total":2}`
	for _, c := range []struct {
		name  string
		yes   map[string]bool
		reads bool
	}{
		{name: "a question about what holds up the work", yes: map[string]bool{aspectRecords: true, aspectThis: true, aspectBlockers: true, aspectChildren: true}, reads: true},
		{name: "a question about the work", yes: map[string]bool{aspectRecords: true, aspectThis: true, aspectWork: true, aspectChildren: true}, reads: true},
		{name: "control: a question about the sub-issues alone", yes: map[string]bool{aspectRecords: true, aspectThis: true, aspectChildren: true}},
	} {
		run := ferryRun("[FERRY-8](1) is in testing.")
		run.yes = c.yes
		run.reads["/api/v2/issues?limit=250&parent=FERRY-7"] = children
		run.reads["/api/v2/issues/FERRY-8/comments?limit=100"] = `{"items":[{"id":"c8","author":{"kind":"user","id":"femi@example.com"},"body":"Rows taller than a page are the hard case.","created_at":"2026-11-16T15:00:00Z"}],"total":1}`
		run.reads["/api/v2/issues/FERRY-8/messages?limit=50"] = `{"items":[{"id":"m8","author":{"kind":"session","id":"s-tester"},"body":"41 of 44 checks pass.","created_at":"2026-11-18T11:45:00Z"}],"total":1}`
		if _, err := Answer(t.Context(), run, Request{Words: "what holds up the winter work", Issue: "FERRY-7", Path: "/issues/FERRY-7", Now: noon}); err != nil {
			t.Fatal(err)
		}
		facts := factsOf(run)
		if got := strings.Contains(facts, "Rows taller than a page") && strings.Contains(facts, "41 of 44 checks pass"); got != c.reads {
			t.Errorf("%s: the comment and the message of the open sub-issue FERRY-8 are given %t, want %t:\n%.3000s", c.name, got, c.reads, facts)
		}
		if slices.ContainsFunc(readPaths(run), func(path string) bool { return strings.HasPrefix(path, "/api/v2/issues/FERRY-9/") }) {
			t.Errorf("%s: the closed sub-issue FERRY-9 is read: %v", c.name, readPaths(run))
		}
	}
}

func TestTheSubIssuesInWorkAreTheOnesWhoseThreadsAreRead(t *testing.T) {
	child := func(n int, status string) string {
		return fmt.Sprintf(`{"key":"FERRY-%d","title":"Winter part %d","status":%q,"created_at":"2026-11-01T09:00:00Z"}`, n, n, status)
	}
	for _, c := range []struct {
		name, status string
		reads        bool
	}{
		{name: "a sub-issue in testing after four waiting ones", status: "testing", reads: true},
		{name: "control: a fifth waiting sub-issue", status: "backlog"},
	} {
		run := ferryRun("[FERRY-25](1) is in testing.")
		run.yes = map[string]bool{aspectRecords: true, aspectThis: true, aspectBlockers: true, aspectChildren: true}
		run.reads["/api/v2/issues?limit=250&parent=FERRY-7"] = `{"items":[` + strings.Join([]string{child(21, "backlog"), child(22, "todo"), child(23, "todo"), child(24, "backlog"), child(25, c.status)}, ",") + `],"total":5}`
		if _, err := Answer(t.Context(), run, Request{Words: "what holds up the winter work", Issue: "FERRY-7", Path: "/issues/FERRY-7", Now: noon}); err != nil {
			t.Fatal(err)
		}
		if got := slices.Contains(readPaths(run), "/api/v2/issues/FERRY-25/comments?limit=100"); got != c.reads {
			t.Errorf("%s: the comments of FERRY-25 are read %t, want %t: %v", c.name, got, c.reads, readPaths(run))
		}
	}
}

func TestARosterOfMoreThanAThousandSessionsIsReadWholeAndOneOfMoreThanTheListedRowsIsSaidToBeCut(t *testing.T) {
	for _, tc := range []struct {
		count int
		cut   bool
	}{{1001, false}, {ListedRows + 1, true}} {
		run := rosterRun(sessions(0, tc.count))
		ask(t, run, "what is the agent doing on FERRY-7")
		facts := factsOf(run)
		if cut := strings.Contains(facts, "Dispatch could not read the whole agent roster"); cut != tc.cut {
			t.Errorf("a roster of %d sessions is said to be cut: %t; want %t", tc.count, cut, tc.cut)
		}
	}
}
