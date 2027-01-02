package going_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/goingtest"
	"github.com/sjawhar/envoy/internal/contracts"
)

// TestNumberFormsGivesEachNumberAsItIsWritten: a decimal stays whole, a number joined to its unit
// is its number, the commas between thousands go, and the words of a link are read. A key, an
// id, the target of a link, references side by side, a date and a time give no number.
func TestNumberFormsGivesEachNumberAsItIsWritten(t *testing.T) {
	t.Parallel()
	for text, want := range map[string][]string{
		"| 7.5 days | 9d | 1,200 |":                            {"7.5", "9", "1200"},
		"P1 has 3 at 10:30":                                    {"1", "3"},
		"DEMO-7 and INFRA-1588":                                nil,
		"[3 sailings](1) and [2] at https://ferry.example/7":   {"3"},
		"[3](dispatch://DEMO-7) and [7.5 days](1)":             {"3", "7.5"},
		"3 December, 2026-12-03 and 4 January 2027":            nil,
		"0192e4f1-9a2b-7c3d-8e4f-5a6b7c8d9e0f at 4d97fbcf90a7": nil,
		"2026-11-18T09:35:00Z and 18 November, 09:35 UTC":      nil,
		"[1][2] and [3](1)":                                    {"3"},
		"ses_01a2d1d8 and 4 runs":                              {"4"},
	} {
		if got := slices.Collect(going.NumberForms(text)); !slices.Equal(got, want) {
			t.Errorf("NumberForms(%q) = %q, want %q", text, got, want)
		}
	}
}

func TestTheShortAnswerOfNoAnswerToAnEmptySeedIsAccepted(t *testing.T) {
	const words = "Dispatch holds no answer to that question."
	model := goingtest.NewModel(t, goingtest.Reply{Final: &goingtest.Final{Answer: words}, Chunk: 5})
	answerer := testAnswerer(t, model, going.AnswererConfig{})
	stream := &answerStream{}
	if err := answerer.Run(t.Context(), (&reads{}).request("who owns the broadcast order", stream), stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}

	stream.ended(t)
	if got := model.Calls(); got != 1 {
		t.Fatalf("model served %d calls, want 1: an answer of no answer to an empty seed is not asked again", got)
	}
	if got, want := stream.text(), `Dispatch holds no answer to that question\.`; got != want {
		t.Errorf("the reader was shown %q, want %q", got, want)
	}
	outcome := stream.reported(t)
	if outcome.StructuredOutput != going.StructuredOutputAccepted || outcome.Final == nil {
		t.Fatalf("outcome = %+v, want the reply accepted", outcome)
	}
	if outcome.Final.Answer != words || outcome.Final.Block.Kind != going.BlockNone {
		t.Errorf("final = %+v, want the answer %q beside no block", outcome.Final, words)
	}
}

func TestTheShortAnswerOfNoAnswerIsAskedForWhatTheItemsShow(t *testing.T) {
	t.Parallel()
	const shows = "The auth route's spec says who reviews the route. The full answer reads the asks, comments and documents of the route."
	runCheckRow(t, checkRow{
		words:   "who owns the broadcast order",
		replies: []string{"Dispatch holds no answer to that question.", shows},
		calls:   2, asked: map[int]string{1: going.NoAnswerBesideItems}, shown: shows,
	})
}

func TestTheShortAnswerOfNoAnswerStandsWhenItSaysItAgainAfterItWasAskedWhatTheItemsShow(t *testing.T) {
	t.Parallel()
	const nothing = "Dispatch holds no answer to this: nothing found mentions a ferry cafe."
	runCheckRow(t, checkRow{
		words:   "who runs the ferry cafe",
		replies: []string{nothing, nothing, "The auth route's spec says who reviews the route."},
		calls:   2, asked: map[int]string{1: going.NoAnswerBesideItems}, shown: nothing,
	})
}

type checkRow struct {
	name    string
	words   string
	replies []string
	calls   int
	asked   map[int]string
	shown   string
}

func runCheckRow(t *testing.T, row checkRow) {
	t.Helper()
	replies := make([]goingtest.Reply, 0, len(row.replies))
	for _, answer := range row.replies {
		replies = append(replies, goingtest.Reply{Final: &goingtest.Final{Answer: answer}, Chunk: 5})
	}
	model := goingtest.NewModel(t, replies...)
	stream := &answerStream{}
	if err := testAnswerer(t, model, going.AnswererConfig{}).Run(t.Context(), testReads().request(row.words, stream), stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}
	stream.ended(t)
	requests := model.Requests()
	if len(requests) != row.calls || len(requests) > contracts.GoingModelCallMax {
		t.Fatalf("the model served %d calls, want %d within %d", len(requests), row.calls, contracts.GoingModelCallMax)
	}
	askedAgain(t, requests, row.asked)
	if got, want := stream.answer(), shownAs(row.shown); got != want {
		t.Errorf("the reader was shown %q, want %q", got, want)
	}
}

func TestTheShortAnswerOfWhatDispatchLacksIsAskedToLeaveItOut(t *testing.T) {
	t.Parallel()
	const (
		words = "what is the planner doing on DEMO-7"
		fixed = "The planner reported its tests on DEMO-7."
	)
	for _, row := range []checkRow{
		{name: "a claim of issues", words: words, replies: []string{"Dispatch holds no DEMO issues in testing.", fixed},
			calls: 2, asked: map[int]string{1: going.NoneWithoutRead}, shown: fixed},
		{name: "a claim of sessions", words: words, replies: []string{"Dispatch has no session that claims DEMO-9.", fixed},
			calls: 2, asked: map[int]string{1: going.NoneWithoutRead}, shown: fixed},
		{name: "a claim of text", words: words, replies: []string{"Dispatch does not have the planner's update.", fixed},
			calls: 2, asked: map[int]string{1: going.NoneWithoutRead}, shown: fixed},
		{name: "a claim of the links between issues", words: words, replies: []string{"Dispatch holds no blocked issues in DEMO.", fixed},
			calls: 2, asked: map[int]string{1: going.NoLinkRead}, shown: fixed},
		{name: "Dispatch's roster is no subject", words: words, replies: []string{"Dispatch's roster holds no rows for DEMO-7."},
			calls: 1, shown: "Dispatch's roster holds no rows for DEMO-7."},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			runCheckRow(t, row)
		})
	}
}

func TestTheShortAnswerToAChartQuestionGivesNoNumberItsWordsDoNot(t *testing.T) {
	t.Parallel()
	const (
		chart  = "Show a chart of the DEMO project's issues by status."
		closed = "Chart the DEMO issues closed in the last 7 days by status."
		fixed  = "The DEMO project's issues are listed on DEMO's board."
	)
	for _, row := range []checkRow{
		{name: "a number the words do not write", words: chart, replies: []string{"DEMO has 42 issues.", fixed},
			calls: 2, asked: map[int]string{1: going.CountsWithoutRead}, shown: fixed},
		{name: "a chart named beside no block", words: chart, replies: []string{"The DEMO issues are charted by status.", fixed},
			calls: 2, asked: map[int]string{1: going.ChartWithoutRead}, shown: fixed},
		{name: "a number the words write", words: closed, replies: []string{"The DEMO issues of the last 7 days are on DEMO's board."},
			calls: 1, shown: "The DEMO issues of the last 7 days are on DEMO's board."},
		{name: "a number inside an issue key", words: chart, replies: []string{"DEMO-12 holds the DEMO issues."},
			calls: 1, shown: "DEMO-12 holds the DEMO issues."},
		{name: "a reply to the ask the rules refuse again", words: chart, replies: []string{"DEMO has 42 issues.", "DEMO has 43 issues."},
			calls: 2, asked: map[int]string{1: going.CountsWithoutRead}, shown: going.UncheckedAnswer},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			runCheckRow(t, row)
		})
	}
}

func TestACountAHitCarriesStands(t *testing.T) {
	t.Parallel()
	const words = "Chart how many open children DEMO-40 has."
	issue := going.Hit{Kind: "issue", ID: "DEMO-40", Title: "The spring count", Href: "/issues/DEMO-40"}
	seed := func() *reads {
		return &reads{hits: []going.Hit{issue}, bodies: map[string]string{
			issue.Key(): "The spring count\nstatus: in_progress; assignee: ada@example.test; open children: 3; claimed by: session s-ada",
		}}
	}
	for _, c := range []struct {
		name    string
		replies []string
		calls   int
		asked   map[int]string
	}{
		{name: "the count the hit carries", replies: []string{"DEMO-40 has 3 open child issues."}, calls: 1},
		{name: "a count no hit carries", replies: []string{"DEMO-40 has 5 open child issues.", "DEMO-40's children are listed on its page."},
			calls: 2, asked: map[int]string{1: going.CountsWithoutRead}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			replies := make([]goingtest.Reply, 0, len(c.replies))
			for _, reply := range c.replies {
				replies = append(replies, goingtest.Reply{Final: &goingtest.Final{Answer: reply}, Chunk: 5})
			}
			model := goingtest.NewModel(t, replies...)
			stream := &answerStream{}
			if err := testAnswerer(t, model, going.AnswererConfig{}).Run(t.Context(), seed().request(words, stream), stream.emit); err != nil {
				t.Fatalf("Run: %v", err)
			}
			stream.ended(t)
			requests := model.Requests()
			if len(requests) != c.calls {
				t.Fatalf("the model served %d calls, want %d", len(requests), c.calls)
			}
			askedAgain(t, requests, c.asked)
		})
	}
}

func TestAReferenceIsNoNumberOfTheAnswer(t *testing.T) {
	t.Parallel()
	const words = "How many open issues does DEMO-40 have as children?"
	hits := []going.Hit{
		{Kind: "issue", ID: "DEMO-38", Title: "The winter count", Href: "/issues/DEMO-38"},
		{Kind: "issue", ID: "DEMO-39", Title: "The autumn count", Href: "/issues/DEMO-39"},
		{Kind: "issue", ID: "DEMO-40", Title: "The spring count", Href: "/issues/DEMO-40"},
	}
	search := &reads{hits: hits, bodies: map[string]string{
		hits[2].Key(): "The spring count\nstatus: in_progress; assignee: ada@example.test; open children: 4; claimed by: nobody",
	}}
	model := goingtest.NewModel(t, goingtest.Reply{Final: &goingtest.Final{Answer: "[DEMO-40](3) has 4 open children."}, Chunk: 5})
	stream := &answerStream{}
	if err := testAnswerer(t, model, going.AnswererConfig{}).Run(t.Context(), search.request(words, stream), stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}
	stream.ended(t)
	requests := model.Requests()
	if len(requests) != 1 {
		t.Fatalf("the model served %d calls, want 1: the reply stands with no ask again", len(requests))
	}
	askedAgain(t, requests, nil)
	if item, ok := stream.first(t, contracts.GoingEventItem).Data.(going.ItemData); !ok || item.Href != hits[2].Href {
		t.Errorf("the item frame is %+v, want hit 3, %s", item, hits[2].Href)
	}
	if got, want := stream.answer(), shownAs("DEMO-40 has 4 open children."); got != want {
		t.Errorf("the reader was shown %q, want %q", got, want)
	}
}

func TestTheShortAnswerToAQuestionOfLinksIsAskedForWhatTheItemsShow(t *testing.T) {
	t.Parallel()
	const (
		blocked = "how many blocked issues are in DEMO?"
		shows   = "The auth route's spec says what DEMO's next change waits on. The full answer reads the links of the DEMO issues."
	)
	for _, row := range []checkRow{
		{name: "what the links decide", words: blocked, replies: []string{"DEMO has no blocked issues.", shows},
			calls: 2, asked: map[int]string{1: going.NoLinkRead}, shown: shows},
		{name: "the no-answer words", words: blocked, replies: []string{"Dispatch holds no answer to that question.", shows},
			calls: 2, asked: map[int]string{1: going.NoAnswerBesideItems}, shown: shows},
		{name: "what the items show", words: blocked, replies: []string{shows}, calls: 1, shown: shows},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			runCheckRow(t, row)
		})
	}
}

func TestTheShortAnswerReplacesAStreamedAnswerTheCheckRefused(t *testing.T) {
	t.Parallel()
	const (
		words    = "Show a chart of the DEMO project's issues by status."
		accepted = "The DEMO issues are listed on DEMO's board."
	)
	for _, c := range []struct {
		name     string
		first    string
		replaced bool
	}{
		{name: "an answer that streamed is replaced", first: "For DEMO, there are 42 issues.", replaced: true},
		{name: "an answer that opens with the no-answer words is withheld, and is refused with no replace", first: "Dispatch holds no answer, but DEMO has 42 issues."},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			model := goingtest.NewModel(t,
				goingtest.Reply{Final: &goingtest.Final{Answer: c.first}, Chunk: 5},
				goingtest.Reply{Final: &goingtest.Final{Answer: accepted}, Chunk: 5})
			stream := &answerStream{}
			if err := testAnswerer(t, model, going.AnswererConfig{}).Run(t.Context(), testReads().request(words, stream), stream.emit); err != nil {
				t.Fatalf("Run: %v", err)
			}
			stream.ended(t)
			if got := model.Calls(); got != 2 {
				t.Fatalf("model served %d calls, want the refused reply and the answer", got)
			}
			names := stream.names()
			stream.replaced(t, c.replaced)
			after := stream.events[slices.Index(names, contracts.GoingEventReplace)+1:]
			var text strings.Builder
			for _, event := range after[:len(after)-1] {
				data, ok := event.Data.(going.TextData)
				if !ok {
					t.Fatalf("stream %v holds a %s frame among the answer's text, want text frames alone before the end", names, event.Name)
				}
				text.WriteString(data.Text)
			}
			if got, want := text.String(), shownAs(accepted); got != want {
				t.Errorf("the reader was shown %q as the answer, want the accepted answer alone, %q", got, want)
			}
			if end, ok := after[len(after)-1].Data.(going.EndData); !ok || end.Words != len(strings.Fields(accepted)) {
				t.Errorf("end = %+v, want the %d words of the accepted answer alone", after[len(after)-1].Data, len(strings.Fields(accepted)))
			}
			outcome := stream.reported(t)
			if outcome.StructuredOutput != going.StructuredOutputAccepted || outcome.Final == nil || outcome.Final.Answer != accepted {
				t.Errorf("outcome = %+v, want %q accepted", outcome, accepted)
			}
		})
	}
}

func shownAs(text string) string {
	var out strings.Builder
	for i := range len(text) {
		if strings.IndexByte("!\"#$%&'()*+,-./:;<=>?@[\\]^_`{|}~", text[i]) >= 0 {
			out.WriteByte('\\')
		}
		out.WriteByte(text[i])
	}
	return out.String()
}

func askedAgain(t *testing.T, requests []goingtest.ReceivedRequest, asked map[int]string) {
	t.Helper()
	for i, request := range requests {
		last := request.Messages[len(request.Messages)-1]
		refusal := last.Role == "user" && strings.HasPrefix(last.Content, "Your answer")
		want, asks := asked[i]
		if refusal != asks || (asks && last.Content != want) {
			t.Errorf("call %d ends with the %s message %q; want the user message %q on a call that asks again alone (asks again: %t)", i+1, last.Role, last.Content, want, asks)
		}
	}
}
