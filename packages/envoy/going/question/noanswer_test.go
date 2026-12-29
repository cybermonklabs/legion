package question

import (
	"strings"
	"testing"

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
	}{
		{name: "a table was drawn", blocks: []going.BlockData{block}, words: []string{"drew it as the table", "Open issues of OPS"}},
		{name: "a table and the closest items", blocks: []going.BlockData{block}, cites: true, words: []string{"drew it as the table", "These items are the closest", "](dispatch://FERRY-7)"}},
		{name: "a read did not answer", missed: []string{"Read the comments of FERRY-7"}, words: []string{"did not answer", "Read the comments of FERRY-7"}},
		{name: "nothing was read and nothing is close", noAnswer: true, words: []string{NoAnswer}},
		{name: "nothing was drawn, and items are close", cites: true, noAnswer: true, words: []string{NoAnswer, "The closest items"}},
	} {
		a := newAnswer(ferryRun(), Request{Words: "which issues of OPS are open"})
		a.blocks, a.missedReads = c.blocks, c.missed
		if c.cites {
			a.cite(Item{Kind: "issue", ID: "FERRY-7", Href: "dispatch://FERRY-7"}, "the winter timetable")
		}
		written := a.fallback()
		if said := strings.Contains(written, NoAnswer); said != c.noAnswer {
			t.Errorf("%s: the answer %q says Dispatch holds no answer: %t, want %t", c.name, written, said, c.noAnswer)
		}
		for _, want := range c.words {
			if !strings.Contains(written, want) {
				t.Errorf("%s: the answer is %q, want it to hold %q", c.name, written, want)
			}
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
