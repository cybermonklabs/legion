package question

import (
	"fmt"
	"strings"
	"testing"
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
	run.reads["/api/v2/projects?limit=200"] = `{"items":[{"key":"OPS","name":"Operations"},{"key":"FERRY","name":"Ferry"}],"total":2}`
	for page := range 4 {
		rows := fmt.Sprintf(`{"items":[%s],"total":%d}`, manyIssues(page*200+1, 200), total)
		run.reads[fmt.Sprintf("/api/v2/issues?limit=200&offset=%d", page*200)] = rows
		run.reads[fmt.Sprintf("/api/v2/issues?limit=200&offset=%d&project=OPS", page*200)] = rows
	}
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
	if strings.Contains(facts, ": 800.") {
		t.Errorf("the facts state the 800 rows read as the count:\n%s", facts)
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
	if err := a.countFact(t.Context(), l, 800); err != nil {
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

func TestNothingIsBlockedSaysWhatWasReadWhenTheListIsCut(t *testing.T) {
	run := opsRun(931, "Nothing that Dispatch read is blocked by [OPS-1](1).")
	run.reads["/api/v2/issues/OPS-1"] = `{"key":"OPS-1","title":"issue 1","status":"todo","priority":2,"labels":[],"blocked_by":[],"created_at":"2026-11-01T09:00:00Z"}`
	run.yes = map[string]bool{aspectBlockers: true}
	ask(t, run, "what is blocked by OPS-1")
	facts := factsOf(run)
	if strings.Contains(facts, "No issue of OPS is blocked by OPS-1.") {
		t.Errorf("the facts say no issue of OPS is blocked, from a cut list:\n%s", facts)
	}
	if !strings.Contains(facts, "that Dispatch read") {
		t.Errorf("the facts do not say which issues were read:\n%s", facts)
	}
}
