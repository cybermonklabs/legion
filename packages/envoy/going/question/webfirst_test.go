package question

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
)

const (
	ferryTurn   = "Who is working on FERRY-7, and what does its open ask say about the timetable?"
	ferryAnswer = "Ana works on FERRY-7. Its open ask wants to know whether the winter timetable is the same for each harbour."
	releaseWeb  = "PostgreSQL 18 is the newest major release, per [its announcement](1)."
)

const ferryTurnHits = `{"items":[
	{"kind":"issue","owner":{"kind":"issue","key":"FERRY-9","title":"Search: highlight the matched words","status":"backlog"},"id":"FERRY-9","snippet":"<mark>Search</mark>: highlight the matched words"},
	{"kind":"ask","owner":{"kind":"issue","key":"FERRY-7","title":"Ferry timetable for winter"},"id":"a7","snippet":"Is the winter timetable the same for each harbour?"},
	{"kind":"issue","owner":{"kind":"issue","key":"FERRY-7","title":"Ferry timetable for winter","status":"in_progress"},"id":"FERRY-7","snippet":"Ferry timetable for winter"}],"total":3}`

var levels = []string{levelFast, levelStandard, "deep"}

func onLevel(run *fakeRun, level string) {
	run.limit, run.calls = goingrun.Levels[level].Calls, 1
}

func heldAskedOf(run *fakeRun) bool {
	return slices.ContainsFunc(run.decided, func(asked []string) bool { return slices.Contains(asked, askHeld) })
}

func recordsJudged(run *fakeRun) bool {
	return slices.ContainsFunc(run.decided, func(asked []string) bool { return slices.Contains(asked, aspectDiscussion) })
}

func stepAt(run *fakeRun, label string) int {
	return slices.IndexFunc(stepsShown(run), func(step string) bool { return strings.HasPrefix(step, label) })
}

// TestAFollowUpThatAsksForTheWebSearchesTheWebAtEachLevel: a question that follows on from a
// question about FERRY-7, asked on its page, and that the first decision reads as one for the web
// and general knowledge and for nothing in Dispatch, searches the web with its own words at each
// level, with the calls the level leaves after the run's first line, and looks at none of its hits.
// The earlier question's words, which name FERRY-7, are no words offered for the search.
func TestAFollowUpThatAsksForTheWebSearchesTheWebAtEachLevel(t *testing.T) {
	const words = "search the web: what is the latest major release of PostgreSQL?"
	for _, level := range levels {
		t.Run(level, func(t *testing.T) {
			run := ferryRun(releaseWeb)
			onLevel(run, level)
			run.yes = map[string]bool{aspectGeneral: true, aspectWeb: true}
			run.picks = map[string]string{pickSearch: "earlier"}
			run.reads[searchFor(words)] = ferryTurnHits
			run.outside = map[string]string{"web_search " + words: releaseResults}
			askOn(t, run, Request{Words: words, Issue: "FERRY-7", Level: level, Earlier: []Turn{{Words: ferryTurn, Answer: ferryAnswer}}})
			if want := []OutsideRead{{Kind: OutsideWebSearch, Query: words}}; !slices.Equal(run.went, want) {
				t.Fatalf("the outside reads were %+v, want one web search with the question's own words", run.went)
			}
			if len(run.inputs) == 0 || !strings.Contains(run.inputs[0], "https://db.example/pg18") {
				t.Errorf("the writer was not given what the web search found: %q", run.inputs)
			}
			if heldAskedOf(run) {
				t.Errorf("the decisions %v looked at the hits of a question that asks for the web and for nothing in Dispatch", run.decided)
			}
		})
	}
}

// TestAGeneralQuestionForTheWebWhoseWordsATitleHoldsSearchesTheWeb: a title that holds most of the
// words of a question that asks for the web and for nothing in Dispatch does not keep it from the
// web: it searches the web, reads no more of Dispatch than its projects, and writes as a general answer.
func TestAGeneralQuestionForTheWebWhoseWordsATitleHoldsSearchesTheWeb(t *testing.T) {
	const words = "what is the latest major release of PostgreSQL"
	for _, level := range levels {
		t.Run(level, func(t *testing.T) {
			run := ferryRun(releaseWeb)
			onLevel(run, level)
			run.yes = map[string]bool{aspectGeneral: true, aspectWeb: true}
			run.reads[searchFor(words)] = `{"items":[{"kind":"issue","owner":{"kind":"issue","key":"FERRY-12","title":"Move to the latest major release of PostgreSQL","status":"backlog"},"id":"FERRY-12","snippet":"Move to the latest major release"}],"total":1}`
			run.outside = map[string]string{"web_search " + words: releaseResults}
			askOn(t, run, Request{Words: words, Level: level})
			if want := []OutsideRead{{Kind: OutsideWebSearch, Query: words}}; !slices.Equal(run.went, want) {
				t.Fatalf("the outside reads were %+v, want one web search with the question's words", run.went)
			}
			if recordsJudged(run) || heldAskedOf(run) {
				t.Errorf("the answer judged what to read of the records or looked at its hits: %v", run.decided)
			}
		})
	}
}

// TestARecordsQuestionForTheWebSearchesTheWebBeforeItReadsTheRecords: a question that the first
// decision reads as one for the web and for Dispatch's records, and that names no project, searches
// the web at each level right after it reads the projects, before the reads of the records spend the
// level's calls, and does not ask again whether it needs the web. Where the server makes no web
// search, the answer says so.
func TestARecordsQuestionForTheWebSearchesTheWebBeforeItReadsTheRecords(t *testing.T) {
	const words = "does our winter timetable plan for the latest major release of PostgreSQL"
	label := "Searched the web for “" + words + "”"
	for _, level := range levels {
		t.Run(level, func(t *testing.T) {
			run := ferryRun("[An announcement](1) names PostgreSQL 18 the newest major release, and [FERRY-7](2) plans for it.")
			onLevel(run, level)
			run.yes = map[string]bool{aspectRecords: true, aspectWeb: true}
			run.outside = map[string]string{"web_search " + words: releaseResults}
			askOn(t, run, Request{Words: words, Level: level})
			if want := []OutsideRead{{Kind: OutsideWebSearch, Query: words}}; !slices.Equal(run.went, want) {
				t.Fatalf("the outside reads were %+v, want one web search with the question's words", run.went)
			}
			searched, projects := stepAt(run, label), stepAt(run, "Read the projects")
			if projects < 0 || searched != projects+1 {
				t.Errorf("the steps are %q, want the projects read and the web search right after it, before the other reads of the records", stepsShown(run))
			}
			if _, asked := run.asked[askWebSearch]; asked {
				t.Errorf("the answer asked again whether the question needs the web: %v", run.decided)
			}
		})
	}
	run := ferryRun("The winter timetable plans for a new release of PostgreSQL.")
	onLevel(run, levelFast)
	run.yes = map[string]bool{aspectRecords: true, aspectWeb: true}
	run.unread = map[string]error{"web_search " + words: OutsideUnread{Reason: "this server has no web search", Unset: true}}
	outcome := askOn(t, run, Request{Words: words, Level: levelFast})
	if said := "Dispatch could not search the web for “" + words + "”, because this server has no web search. An administrator of Dispatch can set it up."; !strings.Contains(outcome.Answer, said) {
		t.Errorf("with no web search on the server, the answer is %q, want it to say %q", outcome.Answer, said)
	}
}

// TestTheHitsOfAnEarlierTurnsSubjectAloneLeaveAFollowUpGeneral: the look at the hits of a question
// that general knowledge alone answers reads what its own search found of other issues than those
// the person's words named in the turns it follows on from. Hits of those issues alone leave it a
// general question with no look, and the look at other hits is not given them. An issue that only an
// earlier answer named is no such subject: its hits still go to the look.
func TestTheHitsOfAnEarlierTurnsSubjectAloneLeaveAFollowUpGeneral(t *testing.T) {
	const words = "what is a timetable in general"
	earlier := []Turn{{Words: ferryTurn, Answer: ferryAnswer}}
	subject := `{"items":[
		{"kind":"ask","owner":{"kind":"issue","key":"FERRY-7","title":"Ferry timetable for winter"},"id":"a7","snippet":"Is the winter timetable the same for each harbour?"},
		{"kind":"issue","owner":{"kind":"issue","key":"FERRY-7","title":"Ferry timetable for winter","status":"in_progress"},"id":"FERRY-7","snippet":"Ferry timetable for winter"}],"total":2}`
	for _, c := range []struct {
		name    string
		hits    string
		earlier []Turn
		looks   bool
	}{
		{name: "the earlier subject's hits alone", hits: subject, earlier: earlier},
		{name: "the same hits with no earlier turn", hits: subject, looks: true},
		{name: "a hit of another issue beside them", hits: ferryTurnHits, earlier: earlier, looks: true},
		{name: "the hits of an issue that only the earlier answer named", hits: subject, earlier: []Turn{{Words: "list the open asks of the ferry project", Answer: ferryAnswer}}, looks: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			run := ferryRun("A timetable lists when each service leaves and arrives.")
			onLevel(run, levelStandard)
			run.yes = map[string]bool{aspectGeneral: true}
			run.reads[searchFor(words)] = c.hits
			askOn(t, run, Request{Words: words, Issue: "FERRY-7", Earlier: c.earlier})
			if looked := heldAskedOf(run); looked != c.looks {
				t.Fatalf("the answer looked at its hits %v, want %v: %v", looked, c.looks, run.decided)
			}
			if at := stepAt(run, "Read the projects"); at >= 0 {
				t.Errorf("a question the look leaves general read the records: %q", stepsShown(run))
			}
			if at := slices.IndexFunc(run.decided, func(asked []string) bool { return slices.Contains(asked, askHeld) }); at >= 0 && len(c.earlier) > 0 &&
				strings.Contains(c.earlier[0].Words, "FERRY-7") && strings.Contains(run.states[at], "FERRY-7") {
				t.Errorf("the look was given the hits of the earlier turn's subject: %s", run.states[at])
			}
		})
	}
}
