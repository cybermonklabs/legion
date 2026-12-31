package question

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
)

const fastCalls = 6

func lineSettle() *Settle {
	questions := AsksQuestions()
	questions["beyond"] = noul("Does `request` ask to post a comment or a message, to write a spec, to delete something, or to run something?")
	return &Settle{State: map[string]any{"this_project": "FERRY"}, Questions: questions,
		Read: func(_ context.Context, found map[string]agentloop.Decision) (Settled, error) {
			if _, held := found[wantsID]; !held {
				return Settled{}, nil
			}
			return Settled{Answers: true}, nil
		}}
}

func TestAFastQuestionWritesItsAnswerWithinItsCalls(t *testing.T) {
	cases := []struct {
		name    string
		run     func() *fakeRun
		request Request
		unread  string
	}{
		{name: "one item", request: Request{Words: "summarise the thread on FERRY-7"}, run: func() *fakeRun {
			run := ferryRun("The thread on [FERRY-7](1) says the winter timetable starts with 3 sailings a day.")
			run.yes = map[string]bool{aspectRecords: true, aspectDiscussion: true}
			return run
		}},
		{name: "a list with a count", request: Request{Words: "how many issues are open"}, run: func() *fakeRun {
			run := ferryRun("One issue of FERRY is open: [FERRY-7](1).")
			run.reads["/api/v2/issues?limit=200&offset=0"] = `{"items":[` + ferryIssue + `],"total":1}`
			run.yes = map[string]bool{aspectRecords: true, aspectListing: true, aspectCount: true}
			return run
		}},
		{name: "a table", request: Request{Words: "a table of the open issues by status"}, run: func() *fakeRun {
			run := ferryRun("The table shows the open issues by status.")
			run.reads["/api/v2/issues?limit=200&offset=0"] = `{"items":[` + ferryIssue + `],"total":1}`
			run.yes = map[string]bool{aspectRecords: true, aspectListing: true, aspectTable: true}
			run.picks = map[string]string{pickShape: shapeTable, pickGroup: "status"}
			return run
		}},
		{name: "general knowledge", request: Request{Words: "explain the CAP theorem"}, run: func() *fakeRun {
			run := ferryRun("The CAP theorem says that a replicated store keeps at most 2 of 3 guarantees. Eric Brewer stated it in 2000.")
			run.yes = map[string]bool{aspectGeneral: true}
			return run
		}},
		{name: "the web", request: Request{Words: "when is high tide at the ferry harbour"}, run: func() *fakeRun {
			run := ferryRun("High tide is at 14:20, per [the harbour's tide page](1).")
			run.yes = map[string]bool{askWebSearch: true}
			run.outside = map[string]string{"web_search when is high tide at the ferry harbour": harbourResults}
			return run
		}},
		{name: "a follow-up", request: Request{Words: "give me two examples of it", Earlier: []Turn{{Words: "what does CRDT stand for",
			Answer: "CRDT stands for conflict-free replicated data type."}}}, run: func() *fakeRun {
			run := ferryRun("Two CRDTs in wide use are a grow-only counter and an observed-remove set.")
			run.yes = map[string]bool{aspectGeneral: true}
			return run
		}},
		{name: "a failed read", request: Request{Words: "what is FERRY-7 about"}, run: func() *fakeRun {
			run := ferryRun("[FERRY-7](1) is about the winter timetable.")
			run.reads["/api/v2/projects?limit=200&offset=0"] = `{"code":"INVALID_LIMIT"}`
			run.statuses = map[string]int{"/api/v2/projects?limit=200&offset=0": 400}
			run.yes = map[string]bool{aspectRecords: true}
			return run
		}},
		{name: "general knowledge and records, with numbers", request: Request{Words: "what is a timetable, and how many sailings does FERRY-7 plan"},
			unread: doOutside, run: func() *fakeRun {
				run := ferryRun("A timetable lists when each trip leaves, often 2 or 3 times a day. [FERRY-7](1) plans 3 sailings a day. It is P1.")
				run.yes = map[string]bool{aspectGeneral: true, aspectRecords: true, aspectDiscussion: true}
				run.records = []string{"FERRY", "P1"}
				return run
			}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			run := c.run()
			run.limit = fastCalls
			request := c.request
			request.Level, request.Now, request.Settle = levelFast, noon, lineSettle()
			outcome, err := Answer(t.Context(), run, request)
			t.Logf("%s: %d model calls, %d typed decisions and %d drafts", c.name, run.calls, len(run.decided), len(run.inputs))
			if err != nil {
				t.Fatalf("the answer ended with %v after %d calls, want it written within %d", err, run.calls, fastCalls)
			}
			if outcome.Answer == "" || run.named(FrameReply) != 1 {
				t.Fatalf("the answer is %q with %d replies, want one reply", outcome.Answer, run.named(FrameReply))
			}
			if run.calls > fastCalls {
				t.Fatalf("the answer made %d model calls, want at most %d", run.calls, fastCalls)
			}
			if first := run.decided[0]; !slices.Contains(first, aspectRecords) || !slices.Contains(first, wantsID) || !slices.Contains(first, "beyond") {
				t.Errorf("the first typed decision asked %q, want the answer's first questions and the line's in one", first)
			}
			for at, asked := range run.decided[1:] {
				if slices.Contains(asked, wantsID) || slices.Contains(asked, "beyond") {
					t.Errorf("typed decision %d asked the line's questions %q again", at+1, asked)
				}
			}
			if c.unread != "" && !strings.Contains(run.inputs[0], c.unread) {
				t.Errorf("the writer is not told that the answer did not %s:\n%s", c.unread, run.inputs[0])
			}
		})
	}
}

func TestAQuestionKeepsItsLastCallForTheWriterAndWithNoneSaysSo(t *testing.T) {
	const written = "[FERRY-7](1) is about the winter timetable."
	last := ferryRun(written)
	last.yes, last.limit, last.calls = map[string]bool{aspectRecords: true}, fastCalls, fastCalls-1
	outcome, err := Answer(t.Context(), last, Request{Words: "what is FERRY-7 about", Issue: "FERRY-7", Level: levelFast, Now: noon})
	if err != nil || len(last.decided) != 0 || len(last.inputs) != 1 || !strings.Contains(outcome.Answer, "winter timetable") {
		t.Fatalf("with one call left the answer is %q after %d decisions and %d drafts (%v), want the call kept for the writer", outcome.Answer, len(last.decided), len(last.inputs), err)
	}
	none := ferryRun(written)
	none.yes, none.limit, none.calls = map[string]bool{aspectRecords: true}, fastCalls, fastCalls
	outcome, err = Answer(t.Context(), none, Request{Words: "what is FERRY-7 about", Issue: "FERRY-7", Level: levelFast, Now: noon})
	if err != nil {
		t.Fatalf("with no call left the answer ended with %v, want one written without the model", err)
	}
	if len(none.inputs) != 0 || none.calls != fastCalls {
		t.Fatalf("with no call left the answer made %d calls and %d drafts, want none", none.calls-fastCalls, len(none.inputs))
	}
	if !strings.HasPrefix(outcome.Answer, noCallLeft) || strings.Contains(outcome.Answer, NoAnswer) || !strings.Contains(outcome.Answer, "FERRY-7") {
		t.Errorf("with no call left the answer is %q, want it to say the level allows no more calls and name the closest item", outcome.Answer)
	}
}
