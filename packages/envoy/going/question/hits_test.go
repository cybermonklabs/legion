package question

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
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

func TestAHitIsReadAsTextSoThatACommentReadWholeIsGivenOnce(t *testing.T) {
	const words = "why can't the ferry of FERRY-7 leave"
	run := ferryRun("[It waits](1).")
	run.yes = map[string]bool{aspectDiscussion: true}
	run.reads["/api/v2/issues/FERRY-7/comments?limit=100"] = `{"items":[{"id":"c1","author":{"kind":"user","id":"ana@example.com"},"body":"It can't leave & waits.","created_at":"2026-11-02T09:00:00Z"}],"total":1}`
	run.reads[searchFor(words)] = `{"items":[
		{"kind":"comment","owner":{"kind":"issue","key":"FERRY-7","title":"Ferry timetable for winter"},"id":"c1","snippet":"It <mark>can&#39;t</mark> leave &amp; waits."},
		{"kind":"comment","owner":{"kind":"issue","key":"FERRY-7","title":"Ferry timetable for winter"},"id":"c9","snippet":"The crew &quot;won&#39;t&quot; sail."}],"total":2}`
	ask(t, run, words)
	facts := factsOf(run)
	if read := strings.Count(facts, "It can't leave & waits."); read != 1 || strings.Contains(facts, "&#39;") {
		t.Errorf("the comment is given %d times as it is written, want once and no HTML entity:\n%.900s", read, facts)
	}
	if !strings.Contains(facts, `The crew "won't" sail.`) {
		t.Errorf("a found comment is not given as it is written:\n%.900s", facts)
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

func readPaths(run *fakeRun) []string {
	return slices.Collect(maps.Values(run.steps))
}

func TestTheDocumentThatIsThePageIsReadWithTheQuestion(t *testing.T) {
	run := ferryRun("[It says](1) to count the life jackets.")
	run.reads["/api/v2/projects/FERRY/artifacts?include=text&issue=none&slug=sailing-checklist"] = `{"items":[{"id":"d1","issue_key":null,"project":"FERRY","slug":"sailing-checklist","name":"Sailing checklist","kind":"doc","latest_version":1,` +
		`"markdown":"# Sailing checklist\n\n1. Count the life jackets.\n2. Start the engine."}],"total":1}`
	outcome := askOn(t, run, Request{Words: "what does this say to do before sailing", Project: "FERRY", Path: "/projects/FERRY/documents/sailing-checklist"})
	if facts := factsOf(run); !strings.Contains(facts, "Count the life jackets.") {
		t.Errorf("the document of the page is not given to the writer:\n%.2000s", facts)
	}
	if !slices.ContainsFunc(outcome.Items, func(item Item) bool { return item.Href == "dispatch://FERRY/artifact/sailing-checklist" }) {
		t.Errorf("the answer cannot link the document of the page: its items are %+v", outcome.Items)
	}
}

func TestADocumentHitWhoseTextHoldsTheQuestionsWordsIsReadWhateverItsRankAndAWeakOneIsNot(t *testing.T) {
	const words = "how do I restore a backup?"
	run := ferryRun("[Pick the snapshot](1).")
	run.picks = map[string]string{pickScope: "FERRY"}
	run.reads[searchFor(words)] = `{"items":[
		{"kind":"issue","owner":{"kind":"issue","key":"FERRY-15","title":"Backups: restore drill for November","status":"backlog"},"id":"FERRY-15","snippet":"<mark>Backups</mark>: <mark>restore</mark> drill for November"},
		{"kind":"issue","owner":{"kind":"issue","key":"FERRY-5","title":"CI: flaky test of the backup restore","status":"todo"},"id":"FERRY-5","snippet":"CI: flaky test of the <mark>backup</mark> <mark>restore</mark>"},
		{"kind":"document","owner":{"kind":"document","project":"FERRY","slug":"backup-runbook","artifact_id":"d2","name":"Backup runbook"},"artifact":{"slug":"backup-runbook","name":"Backup runbook"},"id":"d2",` +
		`"snippet":"<mark>Backup</mark> runbook\n\n## <mark>Restore</mark>\n\n1. Pick the snapshot"},
		{"kind":"document","owner":{"kind":"document","project":"FERRY","slug":"harbour-map","artifact_id":"d3","name":"Harbour map"},"artifact":{"slug":"harbour-map","name":"Harbour map"},"id":"d3",` +
		`"snippet":"The <mark>backup</mark> pier is on the east side."}],"total":4}`
	run.reads["/api/v2/artifacts/d2?include=text"] = `{"id":"d2","project":"FERRY","slug":"backup-runbook","name":"Backup runbook","kind":"doc","latest_version":1,` +
		`"markdown":"# Backup runbook\n\n## Restore\n\n1. Pick the snapshot in the backup console.\n2. Restore it into a new volume named restore-<date>."}`
	run.reads["/api/v2/artifacts/d3?include=text"] = `{"id":"d3","project":"FERRY","slug":"harbour-map","name":"Harbour map","kind":"doc","latest_version":1,"markdown":"# Harbour map\n\nThe backup pier is on the east side."}`
	askOn(t, run, Request{Words: words, Project: "FERRY", Path: "/projects/FERRY"})
	if facts := factsOf(run); !strings.Contains(facts, "restore-<date>") {
		t.Errorf("the runbook that search found third, whose text holds the question's words, is not read:\n%.2000s", facts)
	}
	if slices.Contains(readPaths(run), "/api/v2/artifacts/d3?include=text") {
		t.Errorf("a document hit whose text holds one word of the question is read whole: %v", readPaths(run))
	}
}

func TestADocumentOfAnotherIssueThatSearchFindsByTheQuestionsWordsIsRead(t *testing.T) {
	const words = "what caused the ferry delay on nov 3"
	run := ferryRun("[A storm](1).")
	run.reads[searchFor(words)] = `{"items":[
		{"kind":"issue","owner":{"kind":"issue","key":"FERRY-7","title":"Ferry timetable for winter","status":"in_progress"},"id":"FERRY-7","snippet":"<mark>Ferry</mark> timetable for winter"},
		{"kind":"comment","owner":{"kind":"issue","key":"FERRY-7","title":"Ferry timetable for winter"},"id":"c1","snippet":"The winter timetable starts with 3 sailings a day."},
		{"kind":"document","owner":{"kind":"issue","key":"FERRY-8","title":"Follow-up: write the ferry delay postmortem","status":"done"},"artifact":{"slug":"postmortem","name":"Postmortem: ferry delay"},"id":"p8",` +
		`"snippet":"A storm <mark>caused</mark> the <mark>ferry</mark> <mark>delay</mark> on <mark>Nov</mark> 3"}],"total":3}`
	run.reads["/api/v2/artifacts/p8?include=text"] = `{"id":"p8","issue_key":"FERRY-8","project":"FERRY","slug":"postmortem","name":"Postmortem: ferry delay","kind":"doc","latest_version":1,` +
		`"markdown":"# Postmortem: ferry delay\n\nA storm caused the ferry delay on Nov 3. The ferry left 40 minutes late."}`
	if _, err := Answer(t.Context(), run, Request{Words: words, Issue: "FERRY-7", Path: "/issues/FERRY-7", Now: noon}); err != nil {
		t.Fatal(err)
	}
	if facts := factsOf(run); !strings.Contains(facts, "40 minutes late") {
		t.Errorf("the postmortem of FERRY-8 that search found by the question's words is not read on the page of FERRY-7:\n%.2000s", facts)
	}
}

func TestTheHitsOfTheSubjectSearchTakeNoPlaceOfTheHitsOfTheQuestionsWords(t *testing.T) {
	const words, answer = "what caused the outage on nov 3", "The deploy at 14:10 UTC doubled the retry rate."
	var others []string
	for n := 30; n < 35; n++ {
		others = append(others, fmt.Sprintf(`{"kind":"issue","owner":{"kind":"issue","key":"FERRY-%d","title":"Harbour task %d","status":"todo"},"id":"FERRY-%d","snippet":"Harbour task %d"}`, n, n, n, n))
	}
	for _, c := range []struct {
		name    string
		subject bool
	}{
		{name: "with hits of the subject search", subject: true},
		{name: "control: no hit of the subject search", subject: false},
	} {
		run := ferryRun("[A deploy](1).")
		run.yes = map[string]bool{aspectRecords: true, aspectThis: true}
		run.reads[searchFor(words)] = `{"items":[
			{"kind":"document","owner":{"kind":"issue","key":"FERRY-8","title":"Follow-up: write the postmortem","status":"done"},"artifact":{"slug":"postmortem","name":"Postmortem"},"id":"p8","snippet":"A deploy at"},` +
			strings.Join(others, ",") + `],"total":6}`
		run.reads["/api/v2/artifacts/p8?include=text"] = `{"id":"p8","issue_key":"FERRY-8","project":"FERRY","slug":"postmortem","name":"Postmortem","kind":"doc","latest_version":1,` +
			`"markdown":"# Postmortem\n\nA deploy at 14:10 UTC shipped a new worker. ` + answer + `"}`
		if c.subject {
			run.reads[searchFor("ferry timetable winter")] = `{"items":[
				{"kind":"comment","owner":{"kind":"issue","key":"FERRY-20","title":"Winter: the timetable migration"},"id":"c20","snippet":"The <mark>timetable</mark> is at step 4 of 6."},
				{"kind":"ask","owner":{"kind":"issue","key":"FERRY-21","title":"Winter ferry crews"},"id":"a21","snippet":"Who sails the winter <mark>ferry</mark>?"},
				{"kind":"comment","owner":{"kind":"issue","key":"FERRY-22","title":"Ferry fares for winter"},"id":"c22","snippet":"The winter <mark>ferry</mark> fares hold."}],"total":3}`
		}
		if _, err := Answer(t.Context(), run, Request{Words: words, Issue: "FERRY-7", Path: "/issues/FERRY-7", Now: noon}); err != nil {
			t.Fatal(err)
		}
		facts := factsOf(run)
		if given := strings.Contains(facts, "The winter ferry fares hold."); given != c.subject {
			t.Errorf("%s: the third hit of the subject search is given %t, want %t", c.name, given, c.subject)
		}
		if !strings.Contains(facts, answer) {
			t.Errorf("%s: the postmortem that the question's words found first is not read whole:\n%.3000s", c.name, facts)
		}
		for n := 30; n < 35; n++ {
			if title := fmt.Sprintf("Harbour task %d", n); !strings.Contains(facts, title) {
				t.Errorf("%s: the hit %q of the question's words is not given", c.name, title)
			}
		}
	}
}

func TestAFileThatSearchFindsIsReadAsAFile(t *testing.T) {
	const words = "find the file with the 413 upload error"
	run := ferryRun("[upload-error.txt](1) holds it.")
	run.reads[searchFor(words)] = `{"items":[
		{"kind":"issue","owner":{"kind":"issue","key":"FERRY-9","title":"Upload: files over 20 MB fail without an error","status":"in_progress"},"id":"FERRY-9","snippet":"POST /<mark>upload</mark> <mark>413</mark>"},
		{"kind":"document","owner":{"kind":"issue","key":"FERRY-9","title":"Upload: files over 20 MB fail without an error","status":"in_progress"},"artifact":{"slug":"upload-error-txt","name":"upload-error.txt"},"id":"f1",` +
		`"snippet":"POST /<mark>upload</mark> <mark>413</mark> Request Entity Too Large (<mark>file</mark> size 24.1 MB, limit 20 MB)"}],"total":2}`
	run.reads["/api/v2/artifacts/f1?include=text"] = `{"id":"f1","issue_key":"FERRY-9","project":"FERRY","slug":"upload-error-txt","name":"upload-error.txt","kind":"file","latest_version":1,"latest_version_size":96}`
	run.reads["/api/v2/artifacts/f1/versions/1"] = "POST /upload 413 Request Entity Too Large (file size 24.1 MB, limit 20 MB)\nretry-after: none"
	ask(t, run, words)
	facts := factsOf(run)
	if !strings.Contains(facts, "retry-after: none") || strings.Contains(facts, "is empty") {
		t.Errorf("the file that search found is not read as a file:\n%.2000s", facts)
	}
}

func TestADocumentQuestionWithNoHitListsTheProjectsDocumentsAndReadsTheOneItNames(t *testing.T) {
	const list = `{"items":[
		{"id":"d4","issue_key":null,"project":"FERRY","slug":"life-jacket-guide","name":"Life jacket guide","kind":"doc","latest_version":1},
		{"id":"d3","issue_key":null,"project":"FERRY","slug":"harbour-map","name":"Harbour map","kind":"doc","latest_version":1},
		{"id":"f7","issue_key":"FERRY-7","project":"FERRY","slug":"manifest-csv","name":"manifest.csv","kind":"file","latest_version":1,"latest_version_size":40}],"total":3}`
	for words, read := range map[string]string{"where is the life jacket guide": "d4", "where is the ferry handbook": ""} {
		run := ferryRun("It is [here](1).")
		run.yes = map[string]bool{aspectDocument: true}
		run.picks = map[string]string{pickScope: "FERRY"}
		run.reads["/api/v2/projects/FERRY/artifacts?limit=100"] = list
		run.reads["/api/v2/artifacts/d4?include=text"] = `{"id":"d4","project":"FERRY","slug":"life-jacket-guide","name":"Life jacket guide","kind":"doc","latest_version":1,"markdown":"# Life jacket guide\n\nJackets hang in the blue locker."}`
		run.reads["/api/v2/artifacts/d3?include=text"] = `{"id":"d3","project":"FERRY","slug":"harbour-map","name":"Harbour map","kind":"doc","latest_version":1,"markdown":"# Harbour map\n\nThe pier is on the east side."}`
		askOn(t, run, Request{Words: words, Project: "FERRY", Path: "/projects/FERRY"})
		facts := factsOf(run)
		if !strings.Contains(facts, "Harbour map") || !strings.Contains(facts, "manifest.csv") {
			t.Errorf("%q: the writer is not given the project's documents:\n%.2000s", words, facts)
		}
		if got := strings.Contains(facts, "blue locker"); got != (read == "d4") {
			t.Errorf("%q: the guide is read %v, want %v:\n%.2000s", words, got, read == "d4", facts)
		}
		if slices.Contains(readPaths(run), "/api/v2/artifacts/d3?include=text") {
			t.Errorf("%q: a document whose name holds no word of the question is read whole", words)
		}
	}
}

func TestADocumentQuestionAboutAFileOfItsIssueListsNoDocumentsOfTheProject(t *testing.T) {
	const projectList = "/api/v2/projects/FERRY/artifacts?limit=100"
	for name, c := range map[string]struct {
		file   string
		listed bool
	}{
		"a file of the issue that the question names":                  {file: "crossing.log"},
		"control: a file of the issue that the question does not name": {file: "manifest.csv", listed: true},
	} {
		run := ferryRun("It says the crossing was late.")
		run.yes = map[string]bool{aspectDocument: true}
		run.reads["/api/v2/issues/FERRY-7/artifacts"] = fmt.Sprintf(`{"items":[{"id":"f1","issue_key":"FERRY-7","project":"FERRY","slug":"f1","name":%q,"kind":"file","latest_version":1,"latest_version_size":30}],"total":1}`, c.file)
		run.reads["/api/v2/artifacts/f1/versions/1"] = "09:00 crossing 40 minutes late"
		run.reads[projectList] = `{"items":[{"id":"d3","issue_key":null,"project":"FERRY","slug":"harbour-map","name":"Harbour map","kind":"doc","latest_version":1}],"total":1}`
		askOn(t, run, Request{Words: "what does the log on FERRY-7 say", Issue: "FERRY-7", Path: "/issues/FERRY-7"})
		if got := slices.Contains(readPaths(run), projectList); got != c.listed {
			t.Errorf("%s: the documents of the project are listed %t, want %t: %v", name, got, c.listed, readPaths(run))
		}
		if !strings.Contains(factsOf(run), "40 minutes late") {
			t.Errorf("%s: the file of FERRY-7 is not read:\n%.2000s", name, factsOf(run))
		}
	}
}

func TestAnIssueThatSearchFindsSaysWhoItIsWith(t *testing.T) {
	const words = "state of the backups work"
	run := ferryRun("[FERRY-15](2) is in backlog.")
	run.picks = map[string]string{pickScope: "FERRY"}
	run.reads[searchFor(words)] = `{"items":[
		{"kind":"issue","owner":{"kind":"issue","key":"FERRY-15","title":"Backups: restore drill for November","status":"backlog"},"id":"FERRY-15","snippet":"<mark>Backups</mark>: restore drill for November"}],"total":1}`
	run.reads["/api/v2/issues?key=FERRY-15&limit=1"] = `{"items":[{"key":"FERRY-15","title":"Backups: restore drill for November","status":"backlog","priority":2,"assignee":"femi@example.com","labels":[],"blocked_by":[],"created_at":"2026-11-01T09:00:00Z"}],"total":1}`
	askOn(t, run, Request{Words: words, Project: "FERRY", Path: "/projects/FERRY"})
	if !strings.Contains(run.inputs[0], "FERRY-15 · backlog, with femi@example.com · ") {
		t.Errorf("the issue that search found does not say who it is with:\n%.1500s", run.inputs[0])
	}
}

func TestACommentThatSearchFindsOnAnotherIssueIsReadWithTheNewerCommentsOfItsIssue(t *testing.T) {
	const words = "the winter timetable status"
	for _, c := range []struct {
		name  string
		kind  string
		reads bool
	}{
		{name: "a comment hit", kind: "comment", reads: true},
		{name: "control: an issue hit", kind: "issue"},
	} {
		run := ferryRun("It waits for the window.")
		run.reads[searchFor(words)] = fmt.Sprintf(`{"items":[
			{"kind":%q,"owner":{"kind":"issue","key":"FERRY-20","title":"Winter: the timetable migration","status":"in_progress"},"id":"c20","snippet":"The <mark>timetable</mark> is at step 4 of 6."}],"total":1}`, c.kind)
		run.reads["/api/v2/issues/FERRY-20/comments?limit=100"] = `{"items":[
			{"id":"c20","author":{"kind":"user","id":"chen@example.com"},"body":"The timetable is at step 4 of 6.","created_at":"2026-11-16T09:00:00Z"},
			{"id":"c21","author":{"kind":"user","id":"dana@example.com"},"body":"Step 5, the cutover, waits for the window on 20 November.","created_at":"2026-11-17T10:00:00Z"}],"total":2}`
		askOn(t, run, Request{Words: words, Project: "FERRY", Path: "/projects/FERRY/issues"})
		if got := strings.Contains(factsOf(run), "Step 5, the cutover"); got != c.reads {
			t.Errorf("%s: the newer comment of FERRY-20 is given %t, want %t:\n%.3000s", c.name, got, c.reads, factsOf(run))
		}
	}
}

func TestTheOlderCommentsOfAnIssueGiveTheTimeOfItsNewest(t *testing.T) {
	const words, older, newer = "the winter timetable status", "2026-11-16T09:00:00Z", "2026-11-17T10:00:00Z"
	run := ferryRun("It waits for the window.")
	run.reads[searchFor(words)] = `{"items":[
		{"kind":"comment","owner":{"kind":"issue","key":"FERRY-20","title":"Winter: the timetable migration","status":"in_progress"},"id":"c20","snippet":"The <mark>timetable</mark> is at step 4 of 6."}],"total":1}`
	run.reads["/api/v2/issues/FERRY-20/comments?limit=100"] = `{"items":[
		{"id":"c20","author":{"kind":"user","id":"chen@example.com"},"body":"The timetable is at step 4 of 6.","created_at":"` + older + `"},
		{"id":"c21","author":{"kind":"user","id":"dana@example.com"},"body":"Step 5, the cutover, waits for the window on 20 November.","created_at":"` + newer + `"}],"total":2}`
	askOn(t, run, Request{Words: words, Project: "FERRY", Path: "/projects/FERRY/issues"})
	lines := strings.Split(factsOf(run), "\n")
	head := func(body string) string {
		at := slices.IndexFunc(lines, func(line string) bool { return strings.Contains(line, body) })
		if at < 1 {
			t.Fatalf("no comment holds %q:\n%s", body, factsOf(run))
		}
		return lines[at-1]
	}
	if olderHead := head("at step 4 of 6"); !strings.Contains(olderHead, when(newer, noon)) {
		t.Errorf("the older comment of FERRY-20 does not give the time of the newest, %s: %q", when(newer, noon), olderHead)
	}
	if newestHead := head("Step 5, the cutover"); strings.Contains(newestHead, when(older, noon)) {
		t.Errorf("the newest comment of FERRY-20 gives the time of an older one: %q", newestHead)
	}
}

func TestAQuestionAboutOneIssueSearchesItsSubjectWhereTheWordsDoNotNameIt(t *testing.T) {
	const subject = "ferry timetable winter"
	for _, c := range []struct {
		name, words string
		searched    bool
	}{
		{name: "words that name only the key", words: "is there an open question on FERRY-7", searched: true},
		{name: "control: words that hold the subject", words: "is there an open question on the winter ferry timetable"},
	} {
		run := ferryRun("It waits for the window.")
		run.yes = map[string]bool{aspectRecords: true, aspectThis: true, aspectAsks: true}
		run.reads[searchFor(subject)] = `{"items":[
			{"kind":"issue","owner":{"kind":"issue","key":"FERRY-7","title":"Ferry timetable for winter","status":"in_progress"},"id":"FERRY-7","snippet":"Ferry timetable"},
			{"kind":"comment","owner":{"kind":"issue","key":"FERRY-20","title":"Winter: the timetable migration","status":"in_progress"},"id":"c20","snippet":"The <mark>timetable</mark> is at step 4 of 6."}],"total":2}`
		run.reads["/api/v2/issues/FERRY-20/comments?limit=100"] = `{"items":[
			{"id":"c20","author":{"kind":"user","id":"chen@example.com"},"body":"The timetable is at step 4 of 6.","created_at":"2026-11-16T09:00:00Z"},
			{"id":"c21","author":{"kind":"user","id":"dana@example.com"},"body":"Step 5, the cutover, waits for the window on 20 November.","created_at":"2026-11-17T10:00:00Z"}],"total":2}`
		askOn(t, run, Request{Words: c.words, Issue: "FERRY-7", Path: "/issues/FERRY-7"})
		searched := slices.Contains(readPaths(run), searchFor(subject))
		if searched != c.searched {
			t.Errorf("%s: the subject of FERRY-7 is searched %t, want %t: %v", c.name, searched, c.searched, readPaths(run))
		}
		if made := len(slices.DeleteFunc(readPaths(run), func(path string) bool { return path != searchFor(subject) })); searched && made != 1 {
			t.Errorf("%s: the subject of FERRY-7 is searched %d times, want once: %v", c.name, made, readPaths(run))
		}
		beside := slices.ContainsFunc(run.eachReads, func(paths []string) bool {
			return slices.Contains(paths, searchFor(subject)) && slices.Contains(paths, "/api/v2/issues/FERRY-7/comments?limit=100")
		})
		if beside != c.searched {
			t.Errorf("%s: the subject of FERRY-7 is searched beside the first read of its comments %t, want %t: %v", c.name, beside, c.searched, run.eachReads)
		}
		if got := strings.Contains(factsOf(run), "Step 5, the cutover"); got != c.searched {
			t.Errorf("%s: the newest comment of FERRY-20 is given %t, want %t:\n%.3000s", c.name, got, c.searched, factsOf(run))
		}
	}
}

func TestASuggestionThatWasAcceptedOrRejectedIsGivenAsSuchAndNotAsOpen(t *testing.T) {
	run := ferryRun("One suggestion is open.")
	run.yes = map[string]bool{aspectRecords: true, aspectThis: true, aspectDiscussion: true}
	suggestion := func(id, body, accepted, at string) string {
		return `{"id":"` + id + `","author":{"kind":"user","id":"ana@example.com"},"body":"` + body + `","anchor":{"quote":"Whether the order is saved for each person"},` +
			`"suggestion":{"replace_with":"` + body + `"` + accepted + `},"created_at":"` + at + `"}`
	}
	run.reads["/api/v2/issues/FERRY-7/comments?limit=100"] = `{"items":[` + strings.Join([]string{
		suggestion("s1", "The order is saved for each person.", `,"accepted":false`, "2026-11-16T09:00:00Z"),
		suggestion("s2", "The order is saved for the whole board.", `,"accepted":true`, "2026-11-16T10:00:00Z"),
		suggestion("s3", "The order is saved for each team.", "", "2026-11-16T11:00:00Z"),
		`{"id":"c4","author":{"kind":"user","id":"dana@example.com"},"body":"The order is saved for each sailing.","created_at":"2026-11-16T12:00:00Z"}`,
	}, ",") + `],"total":4}`
	askOn(t, run, Request{Words: "which suggestions on FERRY-7 are open", Issue: "FERRY-7", Path: "/issues/FERRY-7"})
	lines := strings.Split(factsOf(run), "\n")
	head := func(body string) string {
		at := slices.IndexFunc(lines, func(line string) bool { return line == body })
		if at < 1 {
			t.Fatalf("no comment holds %q:\n%s", body, factsOf(run))
		}
		return lines[at-1]
	}
	for _, c := range []struct{ body, state string }{
		{body: "The order is saved for each person.", state: "rejected"},
		{body: "The order is saved for the whole board.", state: "accepted"},
		{body: "The order is saved for each team.", state: "open"},
	} {
		said := head(c.body)
		if !strings.Contains(said, "a suggestion to replace") || !strings.Contains(said, `"Whether the order is saved for each person"`) {
			t.Errorf("the suggestion %q is not given as one, with the text it replaces: %q", c.body, said)
		}
		if got := strings.Contains(said, "not open"); got == (c.state == "open") {
			t.Errorf("the %s suggestion %q is given as open %t: %q", c.state, c.body, !got, said)
		}
		if !strings.Contains(said, c.state) {
			t.Errorf("the suggestion %q is not given as %s: %q", c.body, c.state, said)
		}
	}
	if said := head("The order is saved for each sailing."); strings.Contains(said, "suggestion") {
		t.Errorf("a comment that suggests no edit is given as a suggestion: %q", said)
	}
}

func TestTheNewestCommentsOfALongThreadAreAmongTheItemsTheAnswerChecksFirst(t *testing.T) {
	const words = "the winter timetable status"
	var comments []string
	for n := range 40 {
		comments = append(comments, fmt.Sprintf(`{"id":"b%d","author":{"kind":"user","id":"ben@example.com"},"body":"Backfill batch %d ran; nothing to report.","created_at":"%s"}`,
			n, n, time.Date(2026, 10, 1, n, 0, 0, 0, time.UTC).Format(time.RFC3339)))
	}
	comments = append(comments,
		`{"id":"c20","author":{"kind":"user","id":"chen@example.com"},"body":"The timetable is at step 4 of 6.","created_at":"2026-11-16T09:00:00Z"}`,
		`{"id":"c21","author":{"kind":"user","id":"dana@example.com"},"body":"Step 5, the cutover, waits for the window on 20 November.","created_at":"2026-11-17T10:00:00Z"}`)
	run := ferryRun("It waits for the window.")
	run.reads[searchFor(words)] = `{"items":[
		{"kind":"comment","owner":{"kind":"issue","key":"FERRY-20","title":"Winter: the timetable migration","status":"in_progress"},"id":"c21","snippet":"Step 5 of the <mark>timetable</mark>, the cutover."}],"total":1}`
	run.reads["/api/v2/issues/FERRY-20/comments?limit=100"] = `{"items":[` + strings.Join(comments, ",") + `],"total":` + strconv.Itoa(len(comments)) + `}`
	askOn(t, run, Request{Words: words, Project: "FERRY", Path: "/projects/FERRY/issues"})
	at := slices.IndexFunc(run.decided, func(ids []string) bool {
		return slices.ContainsFunc(ids, func(id string) bool { return strings.HasPrefix(id, answersAsk) })
	})
	if at < 0 {
		t.Fatalf("no decision asks which items answer the question: %v", run.decided)
	}
	var checked struct {
		Items []string `json:"items"`
	}
	if err := json.Unmarshal([]byte(run.states[at]), &checked); err != nil {
		t.Fatal(err)
	}
	if len(checked.Items) < answeringChecked {
		t.Fatalf("the answer checks %d items, fewer than the %d this case needs to prove anything:\n%s", len(checked.Items), answeringChecked, strings.Join(checked.Items, "\n"))
	}
	place := func(body string) int {
		return slices.IndexFunc(checked.Items, func(item string) bool { return strings.Contains(item, body) })
	}
	newest, older := place("Step 5, the cutover"), place("at step 4 of 6")
	if newest < 0 || older < 0 {
		t.Fatalf("the items checked do not hold the two newest comments of FERRY-20, the newest at %d and the one before at %d:\n%s", newest, older, strings.Join(checked.Items, "\n"))
	}
	if newest > older {
		t.Errorf("the newest comment of FERRY-20 is item %d, after the older one at %d", newest, older)
	}
	if oldest := place("Backfill batch 0 ran;"); oldest >= 0 {
		t.Errorf("the oldest comment of FERRY-20 is checked, at %d, before its newer ones", oldest)
	}
}

func TestTheReadsThatAQuestionAboutOneIssueMakesInAnyCaseGoSideBySideAndOnce(t *testing.T) {
	const words = "why can't the ferry of FERRY-7 leave"
	run := ferryRun("[It waits](1).")
	ask(t, run, words)
	var ahead []string
	for _, batch := range run.eachReads {
		if slices.Contains(batch, "/api/v2/issues/FERRY-7/comments?limit=100") {
			ahead = batch
		}
	}
	_, children := childrenOf("FERRY-7")
	_, blocks := blocksOf("FERRY-7")
	read := readPaths(run)
	for _, path := range []string{"/api/v2/issues/FERRY-7/comments?limit=100", children, "/api/v2/issues/FERRY-7/artifacts", blocks} {
		if !slices.Contains(ahead, path) {
			t.Errorf("%s is not read beside the comments of FERRY-7: %v", path, ahead)
		}
		if times := len(slices.DeleteFunc(slices.Clone(read), func(made string) bool { return made != path })); times != 1 {
			t.Errorf("%s is read %d times, want once", path, times)
		}
	}
}
