package question

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

// TestAGeneralQuestionWhoseSearchDidNotAnswerInFullReadsTheRecordsAndSaysSo: a question that the
// first decision reads as one of general knowledge alone, and whose search of Dispatch failed or
// answered degraded, is answered on the records' path, and the writer is told of the search, so that
// the answer says what it could not read. A whole search with no hit leaves it general, as does one
// that left words out of its keyword half, such as a long text pasted to rewrite: that answer says
// nothing of Dispatch.
func TestAGeneralQuestionWhoseSearchDidNotAnswerInFullReadsTheRecordsAndSaysSo(t *testing.T) {
	const words = "what makes a winter ferry crossing rough"
	label := fmt.Sprintf("Searched Dispatch for “%s”", words)
	for _, c := range []struct {
		name   string
		status int
		body   string
		unsure bool
	}{
		{name: "the search failed", status: http.StatusInternalServerError, body: `{"code":"INTERNAL"}`, unsure: true},
		{name: "the search was degraded", status: http.StatusOK, body: `{"items":[],"total":0,"degraded":"meaning_timeout"}`, unsure: true},
		{name: "the search left words out, though its meaning half read every word", status: http.StatusOK, body: `{"items":[],"total":0,"query":{"words_left_out":3}}`},
		{name: "control: a whole search with no hit", status: http.StatusOK, body: `{"items":[],"total":0}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			run := ferryRun("A crossing is rough in a winter storm.")
			run.yes = map[string]bool{aspectGeneral: true}
			run.reads[searchFor(words)] = c.body
			run.statuses = map[string]int{searchFor(words): c.status}
			askOn(t, run, Request{Words: words, Level: levelStandard})
			if len(run.systems) == 0 {
				t.Fatalf("the answer was never written: %q", stepsShown(run))
			}
			told := strings.Contains(factsOf(run), fmt.Sprintf("%q", label))
			records := stepAt(run, "Read the projects") >= 0
			general := run.systems[0] == generalAloneRules
			if told != c.unsure || records != c.unsure || general == c.unsure {
				t.Errorf("the writer was told of the search %t, the records were read %t, and the answer was written as general knowledge alone %t; want %t, %t and %t:\n%s",
					told, records, general, c.unsure, c.unsure, !c.unsure, factsOf(run))
			}
		})
	}
}

// TestAnAnswerAfterASearchThatDidNotSearchInFullMaySayNotThatDispatchHoldsNothing: the check of a
// written answer refuses one that says Dispatch holds no answer where the search did not search in
// full, and lets it stand where the search was whole.
func TestAnAnswerAfterASearchThatDidNotSearchInFullMaySayNotThatDispatchHoldsNothing(t *testing.T) {
	for _, partial := range []bool{true, false} {
		a := newAnswer(ferryRun(), Request{Words: "what makes a winter ferry crossing rough"})
		a.look.records, a.partial = true, partial
		if refused := a.check(NoAnswer + "."); (refused != "") != partial {
			t.Errorf("with a search that did not search in full %t, the check of %q is %q", partial, NoAnswer+".", refused)
		}
	}
}

type oneRead struct {
	catalogue goingapi.Catalogue
	name      string
	call      goingapi.Call
}

func (r *oneRead) Catalogue() goingapi.Catalogue { return r.catalogue }

func (r *oneRead) Groups(covered string) map[string]string {
	return map[string]string{NoRead: covered, "work": "The issues of the projects."}
}

func (r *oneRead) Choose(_ context.Context, _ ReadSource, group agentloop.Decision, _ string, left []string) (string, error) {
	if group.Choice != "work" || slices.Contains(left, r.name) {
		return "", nil
	}
	return r.name, nil
}

func (r *oneRead) Fill(context.Context, ReadSource, string, bool) ([]goingapi.Call, string, []string, error) {
	return []goingapi.Call{r.call}, "", nil, nil
}

// TestAnEmptyFilteredReadIsGivenWithItsFilters: a catalogue read whose filters match no record is
// given to the writer with those filters, and without its paging, so that the answer does not read
// as though Dispatch held no such record at all.
func TestAnEmptyFilteredReadIsGivenWithItsFilters(t *testing.T) {
	const name = "GET /api/v2/issues"
	catalogue, err := goingapi.New([]goingapi.Operation{{Name: name, Method: "GET", Pattern: "/api/v2/issues", Group: "work",
		Description: "Lists the issues.", Query: []goingapi.Parameter{{Name: "status"}, {Name: "limit"}}}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	call := goingapi.Call{Method: "GET", Path: "/api/v2/issues", Query: map[string]goingapi.QueryValues{"status": {"blocked"}, "limit": {"50"}}}
	run := ferryRun("No issue is blocked.")
	run.picks = map[string]string{pickReadGroup: "work"}
	run.reads["/api/v2/issues?limit=50&status=blocked"] = `{"items":[],"total":0}`
	if _, err := Answer(t.Context(), run, Request{Words: "Which issues are blocked?", Now: time.Date(2027, 1, 1, 13, 0, 0, 0, time.UTC),
		Reads: &oneRead{catalogue: catalogue, name: name, call: call}, Level: levelStandard}); err != nil {
		t.Fatal(err)
	}
	label := readLabel(catalogue, catalogue.Operations()[0], call.Path, "")
	facts := factsOf(run)
	at := strings.Index(facts, answeredRead(label))
	if at < 0 {
		t.Fatalf("the writer was not given the read %q as one that answered, so this test shows nothing:\n%s", label, facts)
	}
	given, _, _ := strings.Cut(facts[at:], "\n")
	if !strings.Contains(given, "status blocked") || strings.Contains(given, "limit") {
		t.Errorf("the empty read is given without its filter, or with its paging: %q", given)
	}
}

// TestAWholeListBesideASearchThatDidNotSearchInFullIsNotToldAsMissingItems: a count that Dispatch
// read whole rests on no search, so a search of the same words that did not search in full, by
// meaning or by words, is not given to the writer, and the whole count is.
func TestAWholeListBesideASearchThatDidNotSearchInFullIsNotToldAsMissingItems(t *testing.T) {
	const words = "how many issues are there"
	label := fmt.Sprintf("Searched Dispatch for “%s”", words)
	for _, body := range []string{`{"items":[],"total":0,"degraded":"meaning_timeout"}`, `{"items":[],"total":0,"query":{"words_left_out":3}}`} {
		run := opsRun(12, "OPS has [12](1) issues.")
		run.yes = map[string]bool{aspectListing: true}
		run.reads[searchFor(words)] = body
		ask(t, run, words)
		if facts := factsOf(run); strings.Contains(facts, fmt.Sprintf("%q", label)) || !strings.Contains(facts, ": 12.") {
			t.Errorf("after the search %s the writer is told of the search, or is not given the whole count of 12:\n%s", body, facts)
		}
	}
}

// TestAnAnswerThatRestsOnASearchThatDidNotSearchInFullIsToldWhatItCut: where the answer rests on the
// search, the writer is told of the search and of what it cut: the search by meaning, with the
// server's reason, or the number of words it left out.
func TestAnAnswerThatRestsOnASearchThatDidNotSearchInFullIsToldWhatItCut(t *testing.T) {
	const words = "who runs the winter ferry cafe"
	label := fmt.Sprintf("Searched Dispatch for “%s”", words)
	for body, cut := range map[string]string{
		`{"items":[],"total":0,"degraded":"meaning_timeout"}`: "meaning_timeout",
		`{"items":[],"total":0,"query":{"words_left_out":7}}`: " 7 ",
	} {
		run := ferryRun("The search can have missed items.")
		run.yes = map[string]bool{aspectRecords: true}
		run.reads[searchFor(words)] = body
		ask(t, run, words)
		told := ""
		for _, line := range strings.Split(factsOf(run), "\n") {
			if strings.Contains(line, fmt.Sprintf("%q", label)) {
				told = line
			}
		}
		if !strings.Contains(told, cut) {
			t.Errorf("after the search %s the writer is told %q, want the search and what it cut (%q)", body, told, cut)
		}
	}
}

// TestACutListBesideASearchThatDidNotSearchInFullIsStillToldAsCut: a count of a list that Dispatch
// read in part is still the server's count of them all, and never the rows read, when the search
// beside it did not search in full.
func TestACutListBesideASearchThatDidNotSearchInFullIsStillToldAsCut(t *testing.T) {
	const words = "how many issues are there"
	run := opsRun(931, "Dispatch holds [931](1) issues of OPS.")
	run.yes = map[string]bool{aspectListing: true}
	run.reads[searchFor(words)] = `{"items":[],"total":0,"degraded":"meaning_timeout"}`
	ask(t, run, words)
	if facts := factsOf(run); !strings.Contains(facts, "931") || strings.Contains(facts, ": 797.") {
		t.Errorf("the cut list is not given by the server's count of 931, or is given as the 797 rows read:\n%s", facts)
	}
}
