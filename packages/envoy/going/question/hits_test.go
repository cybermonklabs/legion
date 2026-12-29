package question

import (
	"fmt"
	"strings"
	"testing"
)

func searchFor(words string) string {
	return "/api/v2/search-results?" + query(map[string]string{"q": words, "limit": "10"})
}

func TestAnOldCommentThatSearchFindsOnTheNamedIssueReachesTheAnswer(t *testing.T) {
	const words, answer = "who operates the cafe on FERRY-7", "Mira operates the dockside cafe."
	run := longThreadRun("[Mira](1) operates it.")
	run.yes = map[string]bool{aspectDiscussion: true}
	run.reads[searchFor(words)] = `{"items":[
		{"kind":"issue","owner":{"kind":"issue","key":"FERRY-7","title":"Ferry timetable for winter","status":"in_progress"},"id":"FERRY-7","snippet":"Ferry timetable"},
		{"kind":"comment","owner":{"kind":"issue","key":"FERRY-7","title":"Ferry timetable for winter"},"id":"c100","snippet":"Mira operates the dockside <mark>cafe</mark>."},
		{"kind":"comment","owner":{"kind":"issue","key":"FERRY-7","title":"Ferry timetable for winter"},"id":"c243","snippet":"comment 243 of the thread"}],"total":3}`
	ask(t, run, words)
	facts := factsOf(run)
	if !strings.Contains(facts, answer) {
		t.Errorf("the comment that answers the question was found by search and is not given to the writer")
	}
	if read := strings.Count(facts, "comment 243 of the thread"); read != 1 {
		t.Errorf("a comment that was read whole is given %d times, want once", read)
	}
}

func TestThePartOfALongDocumentThatSearchFindsReachesTheAnswer(t *testing.T) {
	const words, answer = "who signs the winter plan of FERRY-7", "The harbour master signs the winter plan."
	long := strings.Repeat("The ferry leaves the pier each morning. ", 400) + answer
	for _, named := range []bool{true, false} {
		asked := words
		if !named {
			asked = "who signs the winter plan"
		}
		run := ferryRun("The [harbour master](1) signs it.")
		run.yes = map[string]bool{aspectDocument: true}
		run.reads["/api/v2/issues/FERRY-7/artifacts"] = `{"items":[{"id":"a1","issue_key":"FERRY-7","project":"FERRY","slug":"spec","name":"spec","kind":"doc","primary":true,"latest_version":1}],"total":1}`
		run.reads["/api/v2/artifacts/a1?include=text"] = fmt.Sprintf(`{"id":"a1","issue_key":"FERRY-7","project":"FERRY","slug":"spec","name":"spec","kind":"doc","primary":true,"markdown":%q}`, long)
		run.reads[searchFor(asked)] = `{"items":[{"kind":"document","owner":{"kind":"issue","key":"FERRY-7","title":"Ferry timetable for winter"},"artifact":{"slug":"spec","name":"spec"},"id":"a1","snippet":"The harbour master signs the <mark>winter plan</mark>."}],"total":1}`
		ask(t, run, asked)
		if facts := factsOf(run); !strings.Contains(facts, answer) || !strings.Contains(facts, "read its first") {
			t.Errorf("issue named %v: the part of the document past its first characters was found by search and is not given to the writer", named)
		}
	}
}
