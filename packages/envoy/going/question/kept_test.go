package question

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
)

// cutRun draws a block that holds fewer rows than the reads make, as the server does when the
// block's kind has a limit.
type cutRun struct {
	*fakeRun
	rows int
}

func (r *cutRun) Draw(_ context.Context, block going.RunBlock) (going.BlockData, error) {
	r.drawn = append(r.drawn, block)
	data := going.BlockData{Kind: block.Kind, Title: block.Title}
	for at := range r.rows {
		data.Rows = append(data.Rows, map[string]any{"key": at})
	}
	return data, nil
}

func askRows(t *testing.T, l listing, rows string) []map[string]any {
	t.Helper()
	var read []map[string]any
	if err := json.Unmarshal([]byte(rows), &read); err != nil {
		t.Fatal(err)
	}
	kept, err := l.chain.Run(read)
	if err != nil {
		t.Fatal(err)
	}
	return kept
}

func TestAListingOfAnsweredAsksHoldsTheResolvedOnesAndNeverARetractedOne(t *testing.T) {
	a := newAnswer(ferryRun(), Request{Words: "which asks are answered"})
	l := a.shapeListing(decisions{pickShape: {Choice: shapeTable}, pickStatus: {Choice: "answered"},
		pickSpan: {Choice: "none"}, pickGroup: {Choice: "none"}}, true, "", "")
	kept := askRows(t, l, `[
		{"id":"a1","state":"answered"},
		{"id":"a2","state":"resolved","resolution":{"kind":"answered"}},
		{"id":"a3","state":"resolved","resolution":{"kind":"retracted"}},
		{"id":"a4","state":"open"}]`)
	var ids []string
	for _, row := range kept {
		ids = append(ids, row["id"].(string))
	}
	if strings.Join(ids, ",") != "a1,a2" {
		t.Errorf("the answered asks are %v, want a1 and a2: an open ask is not answered and a retracted one is no answer", ids)
	}
	if l.countable {
		t.Error("the listing says the server can count the answered asks, but the server counts no list it does not filter")
	}
	if l.query.Get("state") == "answered" {
		t.Error("the read asks the server for state=answered, which leaves out every resolved ask")
	}
}

func TestTheIssuesTheQuestionNamesAndDispatchDidNotReadAreSaid(t *testing.T) {
	a := newAnswer(ferryRun(), Request{Words: "what is left in FERRY-7, FERRY-8, FERRY-9, FERRY-10 and FERRY-11"})
	read := a.targets()
	if len(read) != targetsKept {
		t.Fatalf("Dispatch reads %v, want the first %d issues the question names", read, targetsKept)
	}
	facts := strings.Join(a.facts, "\n")
	if !strings.Contains(facts, "names 5 issues") || !strings.Contains(facts, "FERRY-10, FERRY-11") {
		t.Errorf("the facts do not say which named issues were not read:\n%s", facts)
	}
}

func TestABlockThatHoldsFewerRowsThanTheReadsMakeSaysWhatIsLeftOut(t *testing.T) {
	for _, c := range []struct {
		name  string
		kind  string
		rows  int
		drawn int
		said  bool
	}{
		{name: "a table cut by the server", kind: going.BlockTable, rows: 50, drawn: 20, said: true},
		{name: "a chart cut by the server", kind: going.BlockChart, rows: 90, drawn: 60, said: true},
		{name: "a table that holds them all", kind: going.BlockTable, rows: 20, drawn: 20},
		{name: "a number of many rows", kind: going.BlockMetric, rows: 1, drawn: 1},
	} {
		run := &cutRun{fakeRun: ferryRun(), rows: c.drawn}
		a := newAnswer(run, Request{Words: "how many issues are open"})
		if err := a.draw(t.Context(), going.RunBlock{Kind: c.kind, Title: "Issues"}, c.rows); err != nil {
			t.Fatal(err)
		}
		facts := strings.Join(a.facts, "\n")
		if said := strings.Contains(facts, "are not drawn in it"); said != c.said {
			t.Errorf("%s: the facts say what the block leaves out: %t, want %t:\n%s", c.name, said, c.said, facts)
		}
		if c.said && !strings.Contains(facts, "30 others") {
			t.Errorf("%s: the facts do not count the rows left out:\n%s", c.name, facts)
		}
	}
}
