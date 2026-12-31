package question

import (
	"fmt"
	"strings"
	"testing"
)

func TestTheRepliesOfAMessageReachTheAnswer(t *testing.T) {
	run := ferryRun("The thread of [FERRY-7](1) says the harbour is ready.")
	run.yes = map[string]bool{aspectDiscussion: true}
	run.reads["/api/v2/issues/FERRY-7/messages?limit=50"] = `{"items":[{"id":"m1","issue_key":"FERRY-7",
		"author":{"kind":"user","id":"ana@example.com"},"body":"Is the harbour ready for the winter?","created_at":"2026-11-02T09:00:00Z",
		"replies":[{"id":"m2","issue_key":"FERRY-7","author":{"kind":"user","id":"ben@example.com"},
		"body":"The harbour is ready since Monday.","created_at":"2026-11-02T10:00:00Z"}]}],"total":1}`
	ask(t, run, "what did people say on FERRY-7")
	facts := factsOf(run)
	for _, want := range []string{"Is the harbour ready for the winter?", "The harbour is ready since Monday."} {
		if !strings.Contains(facts, want) {
			t.Errorf("the items given to the writer hold no %q:\n%s", want, facts)
		}
	}
}

func TestACutListOfDocumentsIsSaidToTheWriter(t *testing.T) {
	cut := ferryRun("[FERRY-7](1) holds a spec.")
	cut.yes = map[string]bool{aspectDocument: true}
	cut.reads["/api/v2/issues/FERRY-7/artifacts"] = `{"items":[{"id":"a1","issue_key":"FERRY-7","project":"FERRY","slug":"spec",
		"name":"spec","kind":"doc","primary":true,"latest_version":1}],"total":60}`
	cut.reads["/api/v2/artifacts/a1?include=text"] = `{"id":"a1","issue_key":"FERRY-7","project":"FERRY","slug":"spec",
		"name":"spec","kind":"doc","primary":true,"markdown":"The winter timetable."}`
	ask(t, cut, "what do the documents of FERRY-7 hold")
	if facts := factsOf(cut); !strings.Contains(facts, "has 60 documents, and Dispatch read 1 of them") {
		t.Errorf("the writer is not told that the documents were cut:\n%s", facts)
	}
	whole := ferryRun("[FERRY-7](1) holds a spec.")
	whole.yes = map[string]bool{aspectDocument: true}
	whole.reads["/api/v2/issues/FERRY-7/artifacts"] = `{"items":[{"id":"a1","issue_key":"FERRY-7","project":"FERRY","slug":"spec",
		"name":"spec","kind":"doc","primary":true,"latest_version":1}],"total":1}`
	whole.reads["/api/v2/artifacts/a1?include=text"] = `{"id":"a1","issue_key":"FERRY-7","project":"FERRY","slug":"spec",
		"name":"spec","kind":"doc","primary":true,"markdown":"The winter timetable."}`
	ask(t, whole, "what do the documents of FERRY-7 hold")
	if facts := factsOf(whole); strings.Contains(facts, "others are not below") {
		t.Errorf("the writer is told that a whole list was cut:\n%s", facts)
	}
}

func TestAnIssueIsSaidToHoldNoDocumentOnlyWhereTheServerCountsNone(t *testing.T) {
	for _, c := range []struct {
		total int
		none  bool
	}{{0, true}, {3, false}} {
		run := ferryRun("[FERRY-7](1) holds no spec.")
		run.yes = map[string]bool{aspectDocument: true}
		run.reads["/api/v2/issues/FERRY-7/artifacts"] = fmt.Sprintf(`{"items":[],"total":%d}`, c.total)
		ask(t, run, "what do the documents of FERRY-7 hold")
		if said := strings.Contains(factsOf(run), "holds no spec and no file"); said != c.none {
			t.Errorf("an empty page of documents whose total is %d says FERRY-7 holds none: %t, want %t", c.total, said, c.none)
		}
	}
}
