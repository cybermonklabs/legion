package going_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/goingevent"
	"github.com/sjawhar/envoy/going/goingtest"
	"github.com/sjawhar/envoy/internal/contracts"
)

// TestTheShortAnswerOfNoAnswerToAnEmptySeedIsAccepted: where the seeding search found nothing,
// an answer that says Dispatch holds no answer and draws no block is the one answer the card can
// give, so the run accepts it at once, with one model call, and the reader is shown it whole once
// its reply ends.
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

// TestTheShortAnswerOfNoAnswerIsAskedForTheClosestItems: where the seeding search found items, an
// answer that says Dispatch holds no answer is asked for once more, to link the items that come
// closest and say in a few words what each holds that bears on the question (noAnswerBesideItems);
// the reply to that ask stands. An answer that opens with the no-answer words was withheld, so the
// reader is shown the reply the run accepts alone.
func TestTheShortAnswerOfNoAnswerIsAskedForTheClosestItems(t *testing.T) {
	t.Parallel()
	const closest = "Nothing names the owner, but the auth route's spec says who reviews it."
	runCheckRow(t, checkRow{
		words:   "who owns the broadcast order",
		replies: []string{"Dispatch holds no answer to that question.", closest},
		calls:   2, asked: map[int]string{1: going.NoAnswerBesideItems}, shown: closest,
	})
}

// checkRow is one run of the check: the words, the model's replies in order, the calls the run
// makes, the sentence each call that asks again ends with by its index from 0, and the answer the
// reader is shown.
type checkRow struct {
	name    string
	words   string
	replies []string
	calls   int
	asked   map[int]string
	shown   string
}

// runCheckRow runs row and holds it to what it says.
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

// TestTheShortAnswerOfWhatDispatchLacksIsAskedToLeaveItOut: the card's call made its one search
// and no read, so nothing it found shows that Dispatch lacks something. An answer that says it
// does - a sentence whose subject is Dispatch and whose verb is a denied hold or have, other than
// the no-answer words - is asked for once more, to leave that claim out (noneWithoutRead), and
// the reply to that ask stands. One that says what the blocks between issues decide is asked to
// say the question needs the full answer instead (noLinkRead). "Dispatch's roster holds no rows"
// is no such claim, nor is the no-answer sentence.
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

// TestTheShortAnswerToAChartQuestionGivesNoNumberItsWordsDoNot: to words that name a chart, a table
// or a kind of block that draws counts, every number the card gives is one the words write on
// their own - a number inside an issue key, a date or a time among them, is none - since nothing
// the card's run found returned a count, and no block is drawn beside it. A reply that writes
// another number is asked to leave it out and name no chart (countsWithoutRead); one that names a
// chart, a graph, a plot or a table is asked to name none (chartWithoutRead). The reply to that ask
// stands where the rules pass it, and is replaced by the server's own sentence where they do not.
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

// TestACountAHitCarriesStands: a number one of the seed's items carries is backed by that item, as
// a number the words write is: to words that name a chart, a reply that gives the open-children
// count an issue hit's fields carry stands at once, and one that gives a count no item carries is
// still asked to leave it out (countsWithoutRead).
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

// TestAReferenceIsNoNumberOfTheAnswer: the call names each hit by a reference number, and the check
// reads each reference in a link's target as its hit, so the number is never one of the answer's
// own (answerNumbers): to words that ask how many, a reply that links hit 3 by its reference and
// gives the count hit 3 carries stands with no ask again, and reaches the reader with hit 3 as its
// item. Read before its references are mapped, the reply would be refused for the 3
// (countsWithoutRead) (INFRA-1588 plan v43).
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
	if item, ok := stream.first(t, contracts.GoingEventItem).Data.(goingevent.ItemData); !ok || item.Href != hits[2].Href {
		t.Errorf("the item frame is %+v, want hit 3, %s", item, hits[2].Href)
	}
	if got, want := stream.answer(), shownAs("DEMO-40 has 4 open children."); got != want {
		t.Errorf("the reader was shown %q, want %q", got, want)
	}
}

// TestTheShortAnswerToAQuestionOfLinksIsAskedForTheClosestItems: no item the card's run found holds
// the blocks and blocked_by links between issues, so an answer to words that ask about them that
// says what they decide is asked for once more, to link the items that come closest instead
// (noLinkRead), and one that says Dispatch holds no answer is asked the same way
// (noAnswerBesideItems); that reply stands. An answer of the closest items passes.
func TestTheShortAnswerToAQuestionOfLinksIsAskedForTheClosestItems(t *testing.T) {
	t.Parallel()
	const (
		blocked = "how many blocked issues are in DEMO?"
		closest = "The auth route's spec says what DEMO's next change waits on."
	)
	for _, row := range []checkRow{
		{name: "what the links decide", words: blocked, replies: []string{"DEMO has no blocked issues.", closest},
			calls: 2, asked: map[int]string{1: going.NoLinkRead}, shown: closest},
		{name: "the no-answer words", words: blocked, replies: []string{"Dispatch holds no answer to that question.", closest},
			calls: 2, asked: map[int]string{1: going.NoAnswerBesideItems}, shown: closest},
		{name: "the closest items", words: blocked, replies: []string{closest}, calls: 1, shown: closest},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			runCheckRow(t, row)
		})
	}
}

// TestTheShortAnswerReplacesAStreamedAnswerTheCheckRefused: a reply is held to every rule whether
// or not some of its answer has streamed. To words that name a chart, an answer that writes a
// number no item gave after other words streams, and the run sends one replace frame before the
// model is asked again; the reader is then shown the answer of the reply the run accepts alone,
// from its first word, and the end counts its words alone. An answer that opens with the
// no-answer words is withheld, so the check refuses a reply none of whose words streamed, and no
// replace frame is sent.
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
				data, ok := event.Data.(goingevent.TextData)
				if !ok {
					t.Fatalf("stream %v holds a %s frame among the answer's text, want text frames alone before the end", names, event.Name)
				}
				text.WriteString(data.Text)
			}
			if got, want := text.String(), shownAs(accepted); got != want {
				t.Errorf("the reader was shown %q as the answer, want the accepted answer alone, %q", got, want)
			}
			if end, ok := after[len(after)-1].Data.(goingevent.EndData); !ok || end.Words != len(strings.Fields(accepted)) {
				t.Errorf("end = %+v, want the %d words of the accepted answer alone", after[len(after)-1].Data, len(strings.Fields(accepted)))
			}
			outcome := stream.reported(t)
			if outcome.StructuredOutput != going.StructuredOutputAccepted || outcome.Final == nil || outcome.Final.Answer != accepted {
				t.Errorf("outcome = %+v, want %q accepted", outcome, accepted)
			}
		})
	}
}

// shownAs is text as a text frame carries it: every ASCII punctuation byte behind a backslash
// (TextData).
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

// askedAgain checks where a run asked the model again: the call at each index of asked, from 0,
// ends with the user message that is the sentence at that index, and no other call ends with a
// user message that begins "Your answer", as every sentence that asks again does.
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
