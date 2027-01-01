package question

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going"
)

func factsOf(run *fakeRun) string {
	if len(run.inputs) == 0 {
		return ""
	}
	return run.inputs[0]
}

func manyIssues(from, count int) string {
	var b strings.Builder
	for n := range count {
		if n > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"key":"OPS-%d","title":"issue %d","status":"todo","priority":2,"labels":[],"blocked_by":[],"created_at":"2026-11-01T09:00:00Z"}`, from+n, from+n)
	}
	return b.String()
}

func opsRun(total int, written ...string) *fakeRun {
	run := ferryRun(written...)
	run.reads["/api/v2/projects?limit=200&offset=0"] = `{"items":[{"key":"OPS","name":"Operations"},{"key":"FERRY","name":"Ferry"}],"total":2}`
	run.lists = append(run.lists, servedList("/api/v2/issues", []string{"", "project=OPS"}, rowsOf(1, total, issueRow)))
	for _, filters := range []string{"", "&open=true", "&project=OPS", "&open=true&project=OPS"} {
		run.reads["/api/v2/issues?limit=1&offset=0"+filters] = fmt.Sprintf(`{"items":[],"total":%d}`, total)
	}
	run.reads["/api/v2/asks?limit=200&offset=0&state=all"] = `{"items":[],"total":0}`
	return run
}

func TestACountOfACutListIsTheServersCountAndNeverTheRowsRead(t *testing.T) {
	run := opsRun(931, "Dispatch holds [931](1) issues of OPS.")
	run.yes = map[string]bool{aspectListing: true}
	ask(t, run, "how many issues are there")
	facts := factsOf(run)
	if !strings.Contains(facts, "931") || !strings.Contains(facts, "the server's count") {
		t.Errorf("the facts hold no server count of the issues:\n%s", facts)
	}
	if strings.Contains(facts, ": 797.") {
		t.Errorf("the facts state the 797 rows read as the count:\n%s", facts)
	}
}

func TestACutListTheServerCannotCountGivesNoNumberForThemAll(t *testing.T) {
	run := opsRun(931)
	a := newAnswer(run, Request{Words: "how many issues have no assignee"})
	for _, person := range []string{"nobody", "ana@example.com"} {
		if shaped := a.shapeListing(decisions{pickShape: {Choice: shapeNumber}, pickStatus: {Choice: "any"}, pickAssignee: {Choice: person},
			pickLabel: {Choice: "any"}, pickWhen: {Choice: "created"}, pickSpan: {Choice: "none"}, pickGroup: {Choice: "none"}}, false, "", ""); shaped.countable {
			t.Fatalf("a listing limited by assignee %q says the server can count it: %v", person, shaped.query)
		}
	}
	l := a.shapeListing(decisions{pickShape: {Choice: shapeNumber}, pickStatus: {Choice: "any"}, pickAssignee: {Choice: "ana@example.com"},
		pickLabel: {Choice: "any"}, pickWhen: {Choice: "created"}, pickSpan: {Choice: "none"}, pickGroup: {Choice: "none"}}, false, "", "")
	l.source = listed{total: 931}
	if err := a.countFact(t.Context(), l, make([]map[string]any, 800)); err != nil {
		t.Fatal(err)
	}
	facts := strings.Join(a.facts, "\n")
	if !strings.Contains(facts, "could not count them all") {
		t.Errorf("the facts do not say the list is cut and uncounted:\n%s", facts)
	}
	if strings.Contains(facts, "931") || strings.Contains(facts, "Number of") {
		t.Errorf("the facts give a number for them all:\n%s", facts)
	}
}

func TestAListingTheServerCanCountKeepsItsFiltersInTheCountRead(t *testing.T) {
	a := newAnswer(opsRun(931), Request{Words: "how many bugs of OPS are open"})
	l := a.shapeListing(decisions{pickShape: {Choice: shapeNumber}, pickStatus: {Choice: "open"}, pickAssignee: {Choice: "any"},
		pickLabel: {Choice: "bug"}, pickWhen: {Choice: "created"}, pickSpan: {Choice: "none"}, pickGroup: {Choice: "none"}}, false, "OPS", "")
	if !l.countable {
		t.Fatalf("a listing of open bugs of OPS says the server cannot count it")
	}
	if l.query.Get("open") != "true" || l.query.Get("label") != "bug" || l.query.Get("project") != "OPS" {
		t.Fatalf("the count read is %v, want open, label and project", l.query)
	}
}

func TestAWholeListStillGivesItsCount(t *testing.T) {
	run := ferryRun("One issue of FERRY is open: [FERRY-7](1).")
	run.reads["/api/v2/issues?limit=200&offset=0"] = `{"items":[` + ferryIssue + `],"total":1}`
	run.yes = map[string]bool{aspectListing: true}
	ask(t, run, "which issues are open")
	if facts := factsOf(run); !strings.Contains(facts, "Number of") || !strings.Contains(facts, ": 1.") {
		t.Errorf("a whole list gives no count:\n%s", facts)
	}
}

func TestAReadThatDoesNotAnswerIsSaidAndNeverCountsAsNothingHeld(t *testing.T) {
	for _, status := range []int{401, 403, 503} {
		run := ferryRun(NoAnswer+".", "[FERRY-7](1) is about the winter timetable.")
		run.statuses = map[string]int{"/api/v2/issues/FERRY-7/comments?limit=100": status}
		outcome := ask(t, run, "what does FERRY-7 say about winter")
		facts := factsOf(run)
		if !strings.Contains(facts, "did not answer") || !strings.Contains(facts, "Read the comments of FERRY-7") {
			t.Errorf("status %d: the facts do not name the read that failed:\n%s", status, facts)
		}
		if len(run.inputs) != 2 || !strings.Contains(run.inputs[1], "a read did not answer") {
			t.Errorf("status %d: the model was asked %d times, want a refusal of the no-answer draft", status, len(run.inputs))
		}
		if strings.Contains(outcome.Answer, NoAnswer) {
			t.Errorf("status %d: the answer is %q, which says Dispatch holds nothing after a read failed", status, outcome.Answer)
		}
	}
}

func TestTheNumberOfSubIssuesIsTheServersTotalWhenTheReadIsCut(t *testing.T) {
	run := ferryRun("[FERRY-7](1) has 260 sub-issues.")
	run.reads["/api/v2/issues?limit=250&parent=FERRY-7"] = fmt.Sprintf(`{"items":[%s],"total":260}`, manyIssues(1, 250))
	run.yes = map[string]bool{aspectChildren: true}
	ask(t, run, "how many sub-issues does FERRY-7 have")
	facts := factsOf(run)
	if !strings.Contains(facts, "FERRY-7 has 260 sub-issues") {
		t.Errorf("the facts do not give the server's number of sub-issues:\n%s", facts)
	}
	if strings.Contains(facts, "has 250 sub-issues") {
		t.Errorf("the facts state the rows read as the number of sub-issues:\n%s", facts)
	}
}

func TestWhatAnIssueBlocksIsTheServersOwnListOfItAndNoPagedRead(t *testing.T) {
	const one = `{"key":"OPS-1","title":"issue 1","status":"todo","priority":2,"labels":[],"blocked_by":[],"created_at":"2026-11-01T09:00:00Z"`
	for _, c := range []struct {
		name, blocks, want, never string
	}{
		{"two", `["OPS-2","OPS-9"]`, "OPS-1 blocks 2 issues that the person can see: OPS-2, OPS-9.", "No issue"},
		{"none", `[]`, "No issue that the person can see is blocked by OPS-1.", "blocks 0"},
		{"unread", "", "", "No issue"},
	} {
		t.Run(c.name, func(t *testing.T) {
			run := opsRun(931, "Nothing that Dispatch read is blocked by [OPS-1](1).")
			run.reads["/api/v2/issues/OPS-1"] = one + "}"
			if c.blocks != "" {
				run.reads["/api/v2/issues/OPS-1?include=blocks"] = one + `,"blocks":` + c.blocks + "}"
			}
			run.reads["/api/v2/issues?key=OPS-2&key=OPS-9&limit=2"] = `{"items":[` + manyIssues(2, 1) + `,` + manyIssues(9, 1) + `],"total":2}`
			run.yes = map[string]bool{aspectBlockers: true}
			ask(t, run, "what is blocked by OPS-1")
			facts := factsOf(run)
			if !strings.Contains(facts, c.want) || strings.Contains(facts, c.never) {
				t.Errorf("want %q and never %q in the facts:\n%s", c.want, c.never, facts)
			}
			if c.name == "two" && (!strings.Contains(facts, "OPS-2 is blocked by OPS-1") || !strings.Contains(facts, "OPS-9 is blocked by OPS-1")) {
				t.Errorf("the issues OPS-1 blocks are not given:\n%s", facts)
			}
			for _, path := range run.steps {
				if strings.HasPrefix(path, "/api/v2/issues?limit=200") {
					t.Errorf("the issues of the project were read in pages to find what OPS-1 blocks: %s", path)
				}
			}
		})
	}
}

func TestNoOpenIssueHasWorkOnlyWhereTheServersCountsAgreeWithTheWholeRead(t *testing.T) {
	const counts = "/api/v2/issues?%slimit=1&offset=0&open=true&project=OPS%s"
	unclaimed, live := fmt.Sprintf(counts, "claim=unclaimed&", ""), fmt.Sprintf(counts, "", "&route_status=live")
	none := "No open issue of OPS has a claim or a route to an agent session."
	for _, c := range []struct {
		name   string
		counts map[string]string
		want   string
	}{
		{"the counts agree", map[string]string{unclaimed: `{"items":[],"total":3}`}, none},
		{"a claim the read missed", map[string]string{unclaimed: `{"items":[],"total":2}`}, "Dispatch's own counts say that 1 open issues of OPS have a claim and 0 a route to an agent session"},
		{"a route the read missed", map[string]string{unclaimed: `{"items":[],"total":3}`, live: `{"items":[],"total":1}`}, "Dispatch's own counts say that 0 open issues of OPS have a claim and 1 a route to an agent session"},
		{"no count of the unclaimed", nil, "Dispatch read every issue of OPS and found none that is open with a claim or a route to an agent session, but it could not confirm that with its own count"},
	} {
		t.Run(c.name, func(t *testing.T) {
			run := opsRun(3, "Nothing in [OPS-1](1) is worked on.")
			for _, state := range []string{"live", "holder_unresponsive", "no_holder"} {
				run.reads[fmt.Sprintf(counts, "", "&route_status="+state)] = `{"items":[],"total":0}`
			}
			maps.Copy(run.reads, c.counts)
			run.yes = map[string]bool{aspectWork: true}
			run.picks = map[string]string{pickScope: "OPS"}
			ask(t, run, "what are the agents working on in OPS")
			facts := factsOf(run)
			if !strings.Contains(facts, c.want) {
				t.Errorf("want %q in the facts:\n%s", c.want, facts)
			}
			if c.want != none && strings.Contains(facts, none) {
				t.Errorf("the facts say no open issue has work, which the counts did not confirm:\n%s", facts)
			}
		})
	}
}

func TestTheOpenAsksOfTheProjectAQuestionIsAboutAreReadAndCited(t *testing.T) {
	const asks = "/api/v2/asks?limit=200&offset=0&project=OPS&state=open"
	const rotate = "Should the quartz keys rotate weekly or monthly?"
	const berth = "Which berth does the night ferry use?"
	for _, open := range []int{2, 0} {
		run := opsRun(3, "OPS has 2 open asks.")
		run.reads["/api/v2/projects?limit=200&offset=0"] = fmt.Sprintf(`{"items":[{"key":"OPS","name":"Operations","open_asks":%d},{"key":"FERRY","name":"Ferry","open_asks":0}],"total":2}`, open)
		run.reads[asks] = `{"items":[` +
			`{"id":"k-1","issue_key":"OPS-1","state":"open","question":"` + rotate + `","waiting_on_person":"bo@example.com","created_at":"2026-11-17T09:00:00Z"},` +
			`{"id":"k-2","issue_key":"OPS-2","state":"open","question":"` + berth + `","waiting_on_person":"ana@example.com","created_at":"2026-11-16T09:00:00Z"}],"total":2}`
		run.picks = map[string]string{pickScope: "OPS"}
		if _, err := Answer(t.Context(), run, Request{Words: "Who owns this project, who may see it, and what is open in it?", Project: "OPS", Now: time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)}); err != nil {
			t.Fatal(err)
		}
		facts, read := factsOf(run), slices.Contains(slices.Collect(maps.Values(run.steps)), asks)
		switch {
		case open > 0 && (!read || !strings.Contains(facts, rotate) || !strings.Contains(facts, berth)):
			t.Errorf("a project with %d open asks: read them %v, want both asks in the facts:\n%s", open, read, facts)
		case open == 0 && read:
			t.Errorf("a project with no open ask had its asks read: %v", run.steps)
		}
	}
}

func TestAChartByStatusOfMoreIssuesThanDispatchReadsCountsEachStatus(t *testing.T) {
	counts := map[string]int{"todo": 600, "done": 300, "triage": 31}
	for _, c := range []struct {
		name  string
		total int
		each  bool
	}{
		{name: "more issues than the pages Dispatch reads", total: 931, each: true},
		{name: "control: a read of them all", total: 150},
	} {
		run := opsRun(c.total, "Here is the chart.")
		if !c.each {
			run.reads["/api/v2/issues?limit=200&offset=0&project=OPS"] = fmt.Sprintf(`{"items":[%s],"total":%d}`, manyIssues(1, c.total), c.total)
		}
		for _, status := range statuses {
			run.reads["/api/v2/issues?limit=1&offset=0&project=OPS&status="+status] = fmt.Sprintf(`{"items":[],"total":%d}`, counts[status])
		}
		run.yes = map[string]bool{aspectListing: true, aspectChart: true}
		run.picks = map[string]string{pickShape: shapeChart, pickGroup: "status", pickLabel: "any", pickAssignee: "any", pickStatus: "any", pickScope: "OPS", pickSpan: "none"}
		answered, err := Answer(t.Context(), drawingRun{run}, Request{Words: "chart of the issues of OPS by status", Now: noon})
		if err != nil {
			t.Fatal(err)
		}
		counted := slices.ContainsFunc(readPaths(run), func(path string) bool { return strings.Contains(path, "&status=") })
		if counted != c.each {
			t.Errorf("%s: each status is counted %t, want %t: %v", c.name, counted, c.each, readPaths(run))
		}
		if !c.each {
			if len(answered.Blocks) != 1 {
				t.Errorf("%s: drew %+v, want one block of the rows read", c.name, answered.Blocks)
			}
			continue
		}
		if len(answered.Blocks) != 1 || answered.Blocks[0].Kind != going.BlockChart {
			t.Errorf("%s: drew %+v, want one chart:\n%.2000s", c.name, answered.Blocks, factsOf(run))
			continue
		}
		drawn := map[string]string{}
		for _, row := range answered.Blocks[0].Rows {
			drawn[fmt.Sprint(row["status"])] = fmt.Sprint(row[countColumn])
		}
		if want := map[string]string{"todo": "600", "done": "300", "triage": "31"}; !maps.Equal(drawn, want) {
			t.Errorf("%s: the chart draws %v, want %v", c.name, drawn, want)
		}
		if facts := factsOf(run); strings.Contains(facts, "no count of them all") || strings.Contains(facts, "rows Dispatch read, not all of them") {
			t.Errorf("%s: the facts say the chart is of some of the issues:\n%.2000s", c.name, facts)
		}
	}
}

func TestACountPerStatusKeepsToTheStatusThatTheQuestionNames(t *testing.T) {
	counts := map[string]int{"todo": 600, "done": 300, "triage": 31}
	run := opsRun(931, "The table shows them.")
	for _, status := range statuses {
		run.reads["/api/v2/issues?limit=1&offset=0&project=OPS&status="+status] = fmt.Sprintf(`{"items":[],"total":%d}`, counts[status])
	}
	run.yes = map[string]bool{aspectListing: true}
	run.picks = map[string]string{pickShape: shapeTable, pickGroup: "status", pickLabel: "any", pickAssignee: "any", pickStatus: "todo", pickScope: "OPS", pickSpan: "none"}
	answered, err := Answer(t.Context(), drawingRun{run}, Request{Words: "how many todo issues of OPS are there by status", Now: noon})
	if err != nil {
		t.Fatal(err)
	}
	if len(answered.Blocks) != 1 || len(answered.Blocks[0].Rows) != 1 {
		t.Fatalf("drew %+v, want one block with the one status named:\n%v\n%.2000s", answered.Blocks, readPaths(run), factsOf(run))
	}
	if row := answered.Blocks[0].Rows[0]; fmt.Sprint(row["status"]) != "todo" || fmt.Sprint(row[countColumn]) != "600" {
		t.Errorf("the block's row is %v, want todo with 600", row)
	}
}
