package question

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going"
)

func TestDispatchHoldsNoAnswerIsRefusedUnderABlockItDrew(t *testing.T) {
	a := newAnswer(ferryRun(), Request{Words: "how many issues are open per week"})
	a.blocks = []going.BlockData{{Kind: going.BlockChart, Title: "Issues per week", Rows: []map[string]any{{"week": "2026-11-02", "issues": 3}}}}
	refusal := a.check(NoAnswer + ". The closest items: [FERRY-7](dispatch://FERRY-7)")
	if !strings.Contains(refusal, "no answer under the") {
		t.Errorf("the answer that says Dispatch holds no answer under a drawn chart is refused with %q, want the refusal to name the chart", refusal)
	}
	if held := a.check("The chart shows the open issues of each week."); held != "" {
		t.Errorf("an answer that reads the chart is refused: %s", held)
	}
}

func TestTheAnswerDispatchWritesForItselfSaysWhatItDrewAndWhatItCouldNotRead(t *testing.T) {
	block := going.BlockData{Kind: going.BlockTable, Title: "Open issues of OPS", Rows: []map[string]any{{"key": "OPS-1"}}}
	for _, c := range []struct {
		name     string
		blocks   []going.BlockData
		missed   []string
		cites    bool
		noAnswer bool
		words    []string
		whole    bool
	}{
		{name: "a table was drawn", blocks: []going.BlockData{block}, words: []string{"drew it as the table", "Open issues of OPS"}},
		{name: "a table and the closest items", blocks: []going.BlockData{block}, cites: true, words: []string{"drew it as the table", "These items are the closest", "](dispatch://FERRY-7)"}},
		{name: "a read did not answer", missed: []string{"Read the comments of FERRY-7"}, words: []string{"did not answer", "Read the comments of FERRY-7"}},
		{name: "nothing was read and nothing is close", noAnswer: true, words: []string{NoAnswer}},
		{name: "nothing was drawn, and no item answers", cites: true, noAnswer: true, words: []string{NoAnswer}, whole: true},
	} {
		a := newAnswer(ferryRun(), Request{Words: "which issues of OPS are open"})
		a.blocks, a.missedReads = c.blocks, c.missed
		if c.cites {
			a.cite(Item{Kind: "issue", ID: "FERRY-7", Href: "dispatch://FERRY-7"}, "the winter timetable")
		}
		written := a.fallback(NoAnswer)
		if said := strings.Contains(written, NoAnswer); said != c.noAnswer {
			t.Errorf("%s: the answer %q says Dispatch holds no answer: %t, want %t", c.name, written, said, c.noAnswer)
		}
		for _, want := range c.words {
			if !strings.Contains(written, want) {
				t.Errorf("%s: the answer is %q, want it to hold %q", c.name, written, want)
			}
		}
		if c.whole && written != NoAnswer+"." {
			t.Errorf("%s: the answer is %q, want the one sentence %q", c.name, written, NoAnswer+".")
		}
	}
}

func TestAfterTwoRefusalsTheAnswerNamesTheReadThatDidNotAnswer(t *testing.T) {
	run := ferryRun(NoAnswer+".", NoAnswer+". I looked.")
	run.statuses = map[string]int{"/api/v2/issues/FERRY-7/comments?limit=100": 503}
	outcome := ask(t, run, "what does FERRY-7 say about winter")
	if strings.Contains(outcome.Answer, NoAnswer) {
		t.Errorf("the answer is %q, which says Dispatch holds nothing after a read did not answer", outcome.Answer)
	}
	if !strings.Contains(outcome.Answer, "Read the comments of FERRY-7") {
		t.Errorf("the answer is %q, want it to name the read that did not answer", outcome.Answer)
	}
}

func TestARunThatStartsAgainTakesBackTheWordsAndTheBlocksItShowed(t *testing.T) {
	for _, shown := range []bool{false, true} {
		run := ferryRun("[FERRY-7](1) is about the winter timetable.")
		a := newAnswer(run, Request{Words: "what does FERRY-7 say", Now: time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC), Shown: shown})
		a.blocks = []going.BlockData{{Kind: going.BlockTable, Title: "Sailings"}}
		a.cite(Item{Kind: "issue", ID: "FERRY-7", Href: "dispatch://FERRY-7"}, "the winter timetable")
		if _, err := a.write(t.Context()); err != nil {
			t.Fatal(err)
		}
		if !shown {
			if replaced := run.named(FrameReplace); replaced != 0 {
				t.Errorf("a first run sent %d replace frames, want none", replaced)
			}
			continue
		}
		if len(run.frames) == 0 || run.frames[0].name != FrameReplace {
			t.Fatalf("a run that starts again sends %+v first, want a replace before every block and every piece of text", run.frames)
		}
		if run.frames[0].data != `{"blocks":true}` {
			t.Errorf("the replace of a run that starts again is %s, want it to take back the blocks as well", run.frames[0].data)
		}
	}
}

func TestAChartOfTooFewPointsIsAnsweredWithWhatItWouldHold(t *testing.T) {
	issue := func(key, assignee, closed string) string {
		return fmt.Sprintf(`{"key":%q,"title":"Berth of %s","status":"todo","labels":[],"assignee":%s,"priority":null,"parent":null,"created_at":"2026-11-02T09:00:00Z","closed_at":%s}`, key, key, assignee, closed)
	}
	const gus, ana, nobody = `"gus@example.com"`, `"ana@example.com"`, "null"
	const first, second, october, open = `"2026-11-10T09:00:00Z"`, `"2026-11-13T09:00:00Z"`, `"2026-10-20T09:00:00Z"`, "null"
	for _, c := range []struct {
		name, words, group string
		span               string
		issues             []string
		kind               string
		rows               int
		fact, answer       string
	}{
		{name: "two weeks", words: "chart of closed issues of OPS per week", group: "closed_week",
			issues: []string{issue("OPS-1", gus, first), issue("OPS-2", gus, october)}, kind: going.BlockChart, rows: 2, answer: "drew it as the chart"},
		{name: "one week", words: "chart of closed issues of OPS per week", group: "closed_week",
			issues: []string{issue("OPS-1", gus, first), issue("OPS-2", gus, second), issue("OPS-3", gus, open)}, kind: going.BlockTable, rows: 1,
			fact: "fall in the week of 9 November", answer: "drew it as the table"},
		{name: "no week", words: "chart of closed issues of OPS per week", group: "closed_week",
			issues: []string{issue("OPS-1", gus, open)}, fact: "Number of issues of OPS that are closed: 0.", answer: "There are no issues of OPS that are closed."},
		{name: "no week of the last four", words: "chart of issues of OPS closed per week in the last 4 weeks", group: "closed_week", span: "last_4_weeks",
			issues: []string{issue("OPS-1", gus, october)}, fact: "Number of issues closed in the last 4 weeks of OPS: 0.", answer: "There are no issues closed in the last 4 weeks of OPS."},
		{name: "one month", words: "graph of closed issues of OPS per month", group: "closed_month",
			issues: []string{issue("OPS-1", gus, first), issue("OPS-2", gus, second)}, kind: going.BlockTable, rows: 1,
			fact: "fall in the month of 2026-11", answer: "drew it as the table"},
		{name: "two assignees", words: "chart of issues of OPS by assignee", group: "assignee",
			issues: []string{issue("OPS-1", gus, open), issue("OPS-2", ana, open)}, kind: going.BlockChart, rows: 2, answer: "drew it as the chart"},
		{name: "an assignee and nobody", words: "chart of issues of OPS by assignee", group: "assignee",
			issues: []string{issue("OPS-1", gus, open), issue("OPS-2", nobody, open)}, kind: going.BlockChart, rows: 2, answer: "drew it as the chart"},
		{name: "one assignee", words: "chart of issues of OPS by assignee", group: "assignee",
			issues: []string{issue("OPS-1", gus, open), issue("OPS-2", gus, open)}, kind: going.BlockTable, rows: 1,
			fact: "are in one group by assignee, gus@example.com", answer: "drew it as the table"},
		{name: "no claim holder", words: "chart of issues of OPS by claim holder", group: "claim",
			issues: []string{issue("OPS-1", gus, open), issue("OPS-2", gus, open)}, kind: going.BlockMetric, rows: 1,
			fact: "None of the issues of OPS can be grouped by claim holder", answer: "drew it as the number"},
		{name: "no issue at all", words: "chart of issues of OPS by assignee", group: "assignee",
			fact: "Number of issues of OPS: 0.", answer: "There are no issues of OPS."},
	} {
		run := opsRun(len(c.issues), NoAnswer+".", NoAnswer+". I looked.")
		run.reads["/api/v2/issues?limit=200&offset=0&project=OPS"] = fmt.Sprintf(`{"items":[%s],"total":%d}`, strings.Join(c.issues, ","), len(c.issues))
		run.reads[lastFourWeeksCount] = `{"items":[],"total":0}`
		run.yes = map[string]bool{aspectListing: true, aspectChart: true}
		run.picks = map[string]string{pickShape: shapeChart, pickGroup: c.group, pickLabel: "any", pickAssignee: "any", pickStatus: "any", pickScope: "OPS", pickSpan: c.span}
		answered, err := Answer(t.Context(), drawingRun{run}, Request{Words: c.words, Now: noon})
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		facts := factsOf(run)
		if strings.Contains(facts, "could not draw") || !strings.Contains(facts, c.fact) {
			t.Errorf("%s: the facts do not say %q, or say that a block could not be drawn:\n%.900s", c.name, c.fact, facts)
		}
		if strings.Contains(answered.Answer, NoAnswer) || !strings.Contains(answered.Answer, c.answer) {
			t.Errorf("%s: after two refused answers the answer is %q, want one that says %q", c.name, answered.Answer, c.answer)
		}
		if c.kind == "" {
			if len(answered.Blocks) != 0 {
				t.Errorf("%s: drew %+v, want nothing", c.name, answered.Blocks)
			}
			continue
		}
		if len(answered.Blocks) != 1 || answered.Blocks[0].Kind != c.kind || len(answered.Blocks[0].Rows) != c.rows {
			t.Errorf("%s: drew %+v, want one %s of %d rows", c.name, answered.Blocks, c.kind, c.rows)
		}
	}
}

const lastFourWeeksCount = "/api/v2/issues?closed_from=2026-10-26T00%3A00%3A00Z&closed_to=2026-11-19T00%3A00%3A00Z&limit=1&offset=0&project=OPS"

func TestAWholeReadThatMatchesNothingSaysThereAreNoneOnlyWhereTheServersCountAgrees(t *testing.T) {
	const october = `{"key":"OPS-1","title":"Berth","status":"todo","labels":[],"assignee":"gus@example.com","priority":null,"parent":null,"created_at":"2026-11-02T09:00:00Z","closed_at":"2026-10-20T09:00:00Z"}`
	for _, c := range []struct {
		name, count, want, never string
	}{
		{"the count agrees", `{"items":[],"total":0}`, "Number of issues closed in the last 4 weeks of OPS: 0.", "could not confirm"},
		{"the count holds two", `{"items":[],"total":2}`, "Number of issues closed in the last 4 weeks of OPS: 2. This number is the server's count.", ": 0."},
		{"no count answers", "", "Dispatch read all 1 issues and found no issues closed in the last 4 weeks of OPS among them, but it could not confirm that with its own count", "Number of issues closed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			run := opsRun(1, NoAnswer+".", NoAnswer+". I looked.")
			run.reads["/api/v2/issues?limit=200&offset=0&project=OPS"] = `{"items":[` + october + `],"total":1}`
			if c.count != "" {
				run.reads[lastFourWeeksCount] = c.count
			}
			run.yes = map[string]bool{aspectListing: true, aspectChart: true}
			run.picks = map[string]string{pickShape: shapeChart, pickGroup: "closed_week", pickLabel: "any", pickAssignee: "any", pickStatus: "any", pickScope: "OPS", pickSpan: "last_4_weeks"}
			if _, err := Answer(t.Context(), drawingRun{run}, Request{Words: "chart of issues of OPS closed per week in the last 4 weeks", Now: noon}); err != nil {
				t.Fatal(err)
			}
			facts := factsOf(run)
			if !strings.Contains(facts, c.want) || strings.Contains(facts, c.never) {
				t.Errorf("want %q and never %q in the facts:\n%.1500s", c.want, c.never, facts)
			}
		})
	}
}

func TestAfterTwoRefusalsTheAnswerGivesTheNumberDispatchCounted(t *testing.T) {
	run := opsRun(931, NoAnswer+".", NoAnswer+". I looked.")
	run.yes = map[string]bool{aspectListing: true}
	run.picks = map[string]string{pickScope: "OPS", pickShape: shapeNumber}
	if outcome := ask(t, run, "how many issues of OPS are there"); strings.Contains(outcome.Answer, NoAnswer) || !strings.Contains(outcome.Answer, "The number of issues of OPS is 931") {
		t.Errorf("after two refused answers the answer is %q, want the number that the server counted", outcome.Answer)
	}
}

func TestDoneIssuesAreCalledByDispatchsWordForTheirStatus(t *testing.T) {
	issue := func(key, closed string) string {
		return fmt.Sprintf(`{"key":%q,"title":"Berth of %s","status":"done","labels":[],"assignee":"gus@example.com","priority":null,"parent":null,"created_at":"2026-11-02T09:00:00Z","closed_at":%q}`, key, key, closed)
	}
	run := opsRun(2, "Gus did both.")
	run.reads["/api/v2/issues?limit=200&offset=0&project=OPS"] = `{"items":[` + issue("OPS-1", "2026-11-10T09:00:00Z") + "," + issue("OPS-2", "2026-11-12T09:00:00Z") + `],"total":2}`
	run.yes = map[string]bool{aspectListing: true}
	run.picks = map[string]string{pickShape: shapeTable, pickGroup: "assignee", pickLabel: "any", pickAssignee: "any", pickStatus: "done", pickScope: "OPS"}
	answered, err := Answer(t.Context(), drawingRun{run}, Request{Words: "done issues per person in OPS", Now: noon})
	if err != nil {
		t.Fatal(err)
	}
	facts := factsOf(run)
	if strings.Contains(strings.ToLower(facts), "closed issues") || len(answered.Blocks) != 1 || !strings.HasPrefix(strings.ToLower(answered.Blocks[0].Title), "done issues") {
		t.Errorf("done issues are not called done: blocks %+v, facts:\n%.700s", answered.Blocks, facts)
	}
}
