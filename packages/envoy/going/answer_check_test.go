package going_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/goingtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheShortAnswerIsCheckedAgainstTheReadThatFillsItsBlock: the server fills a block after the
// answer by running the read its spec names, so the run checks a reply against that read. Beside a
// chart whose read the run made, a reply that says Dispatch holds no answer, or that gives none of
// the counts that read holds, is asked for once more, in the same conversation, with a sentence
// that names the read and says it holds the answer, or, beside a chart that read cannot fill, says
// why and names the tables the read holds; a reply of no answer after that read returned rows is
// asked with that sentence alone, though the rule of such rows refuses it too, since both refuse
// the same answer of no answer; beside a chart whose read the run has not made, a reply of no
// answer, or one that writes no count, is asked to make that read first; and beside a block the
// server does not draw, before any read, a reply of no answer is asked to make a read that fills
// the chart the words ask for, as with no block. A reply that gives the counts, and one beside no
// block after the read, are accepted at once. The answer to words that name a chart streams as
// every answer does: a refused reply whose answer streamed is voided by one replace frame, and
// one that opens with the no-answer words waited, so its stream holds none; the reader is shown
// the reply the run accepts alone, after any replace frame.
func TestTheShortAnswerIsCheckedAgainstTheReadThatFillsItsBlock(t *testing.T) {
	const (
		words    = "Show a chart of the DEMO project's issues by status."
		noAnswer = "Dispatch holds no answer to that question."
		noCount  = "DEMO issues by status come from the progress counts."
		counts   = "DEMO has 3 issues in progress and 2 done."
		readTool = "read_progress"
		params   = `{"project":"DEMO"}`
	)
	chart := goingtest.Block{Kind: going.BlockChart, Title: "DEMO by status",
		Spec: `{"source":"read_progress","params":{"project":"DEMO"},"table":"statuses","x":"status","y":"count"}`}
	// A chart's spec takes no series and names no source, so the server draws no block from it.
	undrawn := goingtest.Block{Kind: going.BlockChart, Title: "DEMO by status", Spec: `{"series":[{"name":"issues","points":[3,2]}]}`}
	// A chart of a table the read does not hold, which the server drops.
	unfilled := goingtest.Block{Kind: going.BlockChart, Title: "DEMO by status",
		Spec: `{"source":"read_progress","params":{"project":"DEMO"},"table":"by_status","x":"status","y":"count"}`}
	// The read the chart names, written with other spacing: one object is one read.
	read := goingtest.Reply{ToolCalls: []goingtest.ToolCall{{ID: "call_read", Name: going.ReadProgress, Arguments: `{ "project": "DEMO" }`}}}
	reply := func(answer string, block goingtest.Block) goingtest.Reply {
		return goingtest.Reply{Final: &goingtest.Final{Answer: answer, Block: block}, Chunk: 5}
	}
	for _, c := range []struct {
		name    string
		replies []goingtest.Reply
		// askedAt is the call that asks again, ending with the user message again, or -1 for none.
		askedAt int
		again   string
		answer  string
		reads   int
	}{
		{
			name:    "no answer beside a chart whose read the run made",
			replies: []goingtest.Reply{read, reply(noAnswer, chart), reply(counts, chart)},
			askedAt: 2,
			again:   fmt.Sprintf(going.NoAnswerBesideRead, readTool, params),
			answer:  counts,
			reads:   1,
		},
		{
			name:    "no answer beside a chart its read cannot fill",
			replies: []goingtest.Reply{read, reply(noAnswer, unfilled), reply(counts, chart)},
			askedAt: 2,
			again:   fmt.Sprintf(going.NoAnswerBesideUnfilled, readTool, params, `the read holds no table "by_status"`, "statuses"),
			answer:  counts,
			reads:   1,
		},
		{
			name:    "no answer beside a chart whose read the run has not made",
			replies: []goingtest.Reply{reply(noAnswer, chart), read, reply(counts, chart)},
			askedAt: 1,
			again:   fmt.Sprintf(going.NoAnswerBesideUnread, readTool, params),
			answer:  counts,
			reads:   1,
		},
		{
			name:    "no count beside a chart whose read the run has not made",
			replies: []goingtest.Reply{reply(noCount, chart), read, reply(counts, chart)},
			askedAt: 1,
			again:   fmt.Sprintf(going.NoCountBesideUnread, readTool, params),
			answer:  counts,
			reads:   1,
		},
		{
			name:    "no count beside a chart whose read holds counts",
			replies: []goingtest.Reply{read, reply(noCount, chart), reply(counts, chart)},
			askedAt: 2,
			again:   fmt.Sprintf(going.NoCountBesideRead, readTool, params),
			answer:  counts,
			reads:   1,
		},
		{
			name:    "an answer that names the read it made, and none of its counts, beside the chart that read fills",
			replies: []goingtest.Reply{read, reply("Calling read_progress for DEMO.", chart), reply(counts, chart)},
			askedAt: 2,
			again:   fmt.Sprintf(going.NoCountBesideRead, readTool, params),
			answer:  counts,
			reads:   1,
		},
		{
			name:    "the counts beside a chart whose read holds them",
			replies: []goingtest.Reply{read, reply(counts, chart)},
			askedAt: -1,
			answer:  counts,
			reads:   1,
		},
		{
			name:    "no answer beside a block the server does not draw, before any read",
			replies: []goingtest.Reply{reply(noAnswer, undrawn), read, reply(counts, chart)},
			askedAt: 1,
			again:   fmt.Sprintf(going.NoAnswerBeforeRead, "chart", readTool),
			answer:  counts,
			reads:   1,
		},
		{
			name:    "no count beside no block",
			replies: []goingtest.Reply{read, reply(noCount, goingtest.Block{})},
			askedAt: -1,
			answer:  noCount,
			reads:   1,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			model := goingtest.NewModel(t, c.replies...)
			answerer := testAnswerer(t, model, going.AnswererConfig{})
			stream := &answerStream{}
			request := testReads().request(words, stream)
			reads := 0
			request.Reads = map[string]going.ReadFunc{going.ReadProgress: func(context.Context, json.RawMessage) (going.Read, error) {
				reads++
				return going.Read{Tables: map[string][]map[string]any{"statuses": {
					{"status": "in_progress", "count": 3},
					{"status": "done", "count": 2},
				}}}, nil
			}}
			if err := answerer.Run(t.Context(), request, stream.emit); err != nil {
				t.Fatalf("Run: %v", err)
			}

			stream.ended(t)
			requests := model.Requests()
			if len(requests) != len(c.replies) {
				t.Fatalf("model served %d calls, want %d", len(requests), len(c.replies))
			}
			if c.askedAt >= 0 {
				messages := requests[c.askedAt].Messages
				if last := messages[len(messages)-1]; last.Role != "user" || last.Content != c.again {
					t.Errorf("the call asked again ends with the %s message %q, want the user message %q", last.Role, last.Content, c.again)
				}
			}
			if reads != c.reads {
				t.Errorf("the run read the progress %d times, want %d", reads, c.reads)
			}
			// A refused answer that streamed is voided by one replace frame, and the reader is
			// shown the reply the run accepted alone after it. The text frames escape every
			// punctuation byte, the full stop among them.
			stream.replaced(t, streamedRefusal(c.replies, c.askedAt))
			if got, want := stream.answer(), strings.ReplaceAll(c.answer, ".", `\.`); got != want {
				t.Errorf("the reader was shown %q as the answer, want the reply the run accepted alone, %q", got, want)
			}
			outcome := stream.reported(t)
			if outcome.StructuredOutput != going.StructuredOutputAccepted || outcome.Final == nil || outcome.Final.Answer != c.answer {
				t.Errorf("outcome = %+v, want the reply %q accepted", outcome, c.answer)
			}
		})
	}
}

// TestTheShortAnswerBesideAChartItsReadCannotFillGivesTheCounts: the server drops a chart whose
// spec names a table that the read it names does not hold (Block.Fill), so the reader is shown the
// words alone. Where the run made that read and it holds the counts the question asks for, words
// that give none of them are asked for once more, as they are beside a chart that read fills.
// Those words streamed, so one replace frame voids them, and the reader is shown the reply with
// the counts alone after it.
func TestTheShortAnswerBesideAChartItsReadCannotFillGivesTheCounts(t *testing.T) {
	const (
		words   = "Show a chart of the DEMO project's issues by status."
		noCount = "DEMO issues by status are counted in progress."
		counts  = "DEMO has 3 issues in progress and 2 done."
	)
	// The read holds the table "statuses"; the first reply's chart names "by_status".
	unfilled := goingtest.Block{Kind: going.BlockChart, Title: "DEMO by status",
		Spec: `{"source":"read_progress","params":{"project":"DEMO"},"table":"by_status","x":"status","y":"count"}`}
	chart := goingtest.Block{Kind: going.BlockChart, Title: "DEMO by status",
		Spec: `{"source":"read_progress","params":{"project":"DEMO"},"table":"statuses","x":"status","y":"count"}`}
	read := goingtest.Reply{ToolCalls: []goingtest.ToolCall{{ID: "call_read", Name: going.ReadProgress, Arguments: `{"project":"DEMO"}`}}}
	model := goingtest.NewModel(t, read,
		goingtest.Reply{Final: &goingtest.Final{Answer: noCount, Block: unfilled}, Chunk: 5},
		goingtest.Reply{Final: &goingtest.Final{Answer: counts, Block: chart}, Chunk: 5})
	answerer := testAnswerer(t, model, going.AnswererConfig{})
	stream := &answerStream{}
	request := testReads().request(words, stream)
	request.Reads = map[string]going.ReadFunc{going.ReadProgress: func(context.Context, json.RawMessage) (going.Read, error) {
		return going.Read{Tables: map[string][]map[string]any{"statuses": {
			{"status": "in_progress", "count": 3},
			{"status": "done", "count": 2},
		}}}, nil
	}}
	if err := answerer.Run(t.Context(), request, stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}

	stream.ended(t)
	if got := model.Calls(); got != 3 {
		t.Fatalf("model served %d calls, want 3: words that give none of the counts the read holds are asked for again, also beside a chart that names a table the read does not hold", got)
	}
	stream.replaced(t, true)
	// The text frames escape every punctuation byte, the full stop among them.
	if got, want := stream.answer(), strings.ReplaceAll(counts, ".", `\.`); got != want {
		t.Errorf("the reader was shown %q as the answer, want the reply with the counts alone, %q", got, want)
	}
}

// TestTheCheckRefusesABlockWritingANumberNoReadReturned: the block the server draws beside a reply
// shows only what its read returned, so a title that writes a number no read of the run returned
// and the words do not write, such as the 5 of "Top 5 DEMO statuses", is refused with the sentence
// that names the number and the field (BlockNumber), and the reply asked for again draws the block
// without it. A digit run joined to a word by a hyphen, either part of a decimal, and either end of
// a range is such a number too. A title that writes the person's own number, such as the 7 of
// "closed in the last 7 days", the weeks of "weeks 1-4" or a version the words write, as "Release
// 1.2" beside "v1.2", a range of numbers the words write on their own, as "weeks 1-4" beside
// "weeks 1 to 4", an issue key, a date, a month, a time, or a count the read returned stands as
// written; an en dash joins a range as a hyphen does. A part of the person's number is not theirs:
// beside "release 1.10" a title's 10, and beside "weeks 1-4" or "weeks 1–4" its 4, are refused.
// Either way the block the run reports parses (ParseBlock), so the server draws it.
func TestTheCheckRefusesABlockWritingANumberNoReadReturned(t *testing.T) {
	t.Parallel()
	const (
		words  = "Chart the DEMO issues closed in the last 7 days by status."
		counts = "DEMO has 3 issues in progress and 2 done."
		clean  = "DEMO issues by status"
	)
	chart := func(title string) goingtest.Block {
		return goingtest.Block{Kind: going.BlockChart, Title: title,
			Spec: `{"source":"read_progress","params":{"project":"DEMO"},"table":"statuses","x":"status","y":"count"}`}
	}
	read := goingtest.Reply{ToolCalls: []goingtest.ToolCall{{ID: "call_read", Name: going.ReadProgress, Arguments: `{"project":"DEMO"}`}}}
	for _, c := range []struct {
		name, title string
		// asked is the sentence the run asks again with, and "" where it asks none.
		asked string
		// words is the question where it is not words.
		words string
	}{
		{name: "the person's own number", title: "DEMO issues closed in the last 7 days"},
		{name: "the person's own range", title: "DEMO issues closed in weeks 1-4", words: "Chart the DEMO issues closed in weeks 1-4 by status."},
		{name: "an issue key", title: "Children of DEMO-12 by status"},
		{name: "a date", title: "DEMO issues by status since 2026-11-01"},
		{name: "a time", title: "DEMO issues by status at 07:31Z"},
		{name: "a date with a month's name", title: "DEMO issues by status since November 23, 2026"},
		{name: "a count the read returned", title: "3 DEMO issues in progress"},
		{name: "a number no read returned", title: "Top 5 DEMO statuses", asked: fmt.Sprintf(going.BlockNumber, 5, "title")},
		{name: "a number joined to a word by a hyphen", title: "Top-5 DEMO statuses", asked: fmt.Sprintf(going.BlockNumber, 5, "title")},
		{name: "a decimal", title: "4.5% of DEMO issues by status", asked: fmt.Sprintf(going.BlockNumber, 4, "title")},
		{name: "a range", title: "DEMO statuses in weeks 1-4", asked: fmt.Sprintf(going.BlockNumber, 1, "title")},
		{name: "the person's own version", title: "Release 1.2 DEMO statuses", words: "Chart the DEMO issues of v1.2 by status."},
		{name: "the person's own version after a name", title: "Go 1.22 upgrade DEMO statuses", words: "Chart the DEMO issues of the go1.22 upgrade by status."},
		{name: "a part of the person's version", title: "Top 10 DEMO statuses", words: "Chart the DEMO statuses for release 1.10.", asked: fmt.Sprintf(going.BlockNumber, 10, "title")},
		{name: "an end of the person's range", title: "Top 4 DEMO statuses", words: "Chart the DEMO issues closed in weeks 1-4 by status.", asked: fmt.Sprintf(going.BlockNumber, 4, "title")},
		{name: "a month", title: "DEMO issues by status since 2026-11"},
		{name: "a range of the person's own numbers", title: "DEMO issues closed in weeks 1-4", words: "Chart the DEMO issues closed in weeks 1 to 4 by status."},
		{name: "a range of the person's own numbers, one of them a count", title: "DEMO issues open 2-5 days by status", words: "Chart the DEMO issues open between 2 and 5 days by status."},
		{name: "a range of the person's own years", title: "DEMO issues created 2026-2027 by status", words: "Chart the DEMO issues created in 2026 and 2027 by status."},
		{name: "the person's own number with a leading zero", title: "DEMO issues closed in Week 07 by status", words: "Chart the DEMO issues closed in week 7 by status."},
		{name: "the person's own range with an en dash", title: "DEMO issues closed in weeks 1–4", words: "Chart the DEMO issues closed in weeks 1-4 by status."},
		{name: "an end of the person's range with an en dash", title: "Top 4 DEMO statuses", words: "Chart the DEMO issues closed in weeks 1–4 by status.", asked: fmt.Sprintf(going.BlockNumber, 4, "title")},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			model := goingtest.NewModel(t, read,
				goingtest.Reply{Final: &goingtest.Final{Answer: counts, Block: chart(c.title)}, Chunk: 5},
				goingtest.Reply{Final: &goingtest.Final{Answer: counts, Block: chart(clean)}, Chunk: 5})
			answerer := testAnswerer(t, model, going.AnswererConfig{})
			stream := &answerStream{}
			request := testReads().request(cmp.Or(c.words, words), stream)
			request.Reads = map[string]going.ReadFunc{going.ReadProgress: func(context.Context, json.RawMessage) (going.Read, error) {
				return going.Read{Tables: map[string][]map[string]any{"statuses": {
					{"status": "in_progress", "count": 3},
					{"status": "done", "count": 2},
				}}}, nil
			}}
			if err := answerer.Run(t.Context(), request, stream.emit); err != nil {
				t.Fatalf("Run: %v", err)
			}

			stream.ended(t)
			asked, title := map[int]string{}, c.title
			if c.asked != "" {
				asked[2], title = c.asked, clean
			}
			requests := model.Requests()
			if len(requests) != 2+len(asked) {
				t.Fatalf("model served %d calls, want the read, the reply and %d asks again", len(requests), len(asked))
			}
			askedAgain(t, requests, asked)
			final := stream.reported(t).Final
			if final == nil || final.Block.Title != title {
				t.Fatalf("the run reported %+v, want the chart titled %q", final, title)
			}
			if _, err := going.ParseBlock(final.Block); err != nil {
				t.Errorf("the chart the run reported does not parse, so the server draws none: %v", err)
			}
		})
	}
}

// TestTheLastReplyLosesABlockWritingANumberNoReadReturnedAndKeepsItsAnswer: the reply to the run's
// ask again is the run's last, which the server holds to its own rules (lastRules) as the check
// holds a reply. A block whose title writes a number no read of the run returned is dropped there,
// and the answer is judged beside no block: one the rules pass stands, and the reader is shown it,
// as the check leaves the reader the words alone beside a block the server does not draw. An
// answer that names the chart the dropped block was is refused, since no chart is drawn beside
// it, and so is a blank answer, which leaves the reader nothing once the block goes: the reader is
// given the server's own sentence. A block with no such number is drawn.
func TestTheLastReplyLosesABlockWritingANumberNoReadReturnedAndKeepsItsAnswer(t *testing.T) {
	t.Parallel()
	const (
		words  = "Chart the DEMO issues closed in the last 7 days by status."
		counts = "DEMO has 3 issues in progress and 2 done."
		named  = "The chart shows DEMO has 3 issues in progress and 2 done."
		top    = "Top 5 DEMO statuses"
		clean  = "DEMO issues by status"
	)
	chart := func(title string) goingtest.Block {
		return goingtest.Block{Kind: going.BlockChart, Title: title,
			Spec: `{"source":"read_progress","params":{"project":"DEMO"},"table":"statuses","x":"status","y":"count"}`}
	}
	read := goingtest.Reply{ToolCalls: []goingtest.ToolCall{{ID: "call_read", Name: going.ReadProgress, Arguments: `{"project":"DEMO"}`}}}
	for _, c := range []struct {
		name, answer, title string
		// shown is the answer the reader is shown and the run reports; kind is the kind of the
		// block the run reports.
		shown, kind string
	}{
		{name: "a number no read returned", answer: counts, title: top, shown: counts, kind: going.BlockNone},
		{name: "a number no read returned, beside an answer that names the chart", answer: named, title: top, shown: going.UncheckedAnswer, kind: going.BlockNone},
		{name: "a number no read returned, beside a blank answer", answer: "", title: top, shown: going.UncheckedAnswer, kind: going.BlockNone},
		{name: "no such number", answer: counts, title: clean, shown: counts, kind: going.BlockChart},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			model := goingtest.NewModel(t, read,
				goingtest.Reply{Final: &goingtest.Final{Answer: counts, Block: chart(top)}, Chunk: 5},
				goingtest.Reply{Final: &goingtest.Final{Answer: c.answer, Block: chart(c.title)}, Chunk: 5})
			answerer := testAnswerer(t, model, going.AnswererConfig{})
			stream := &answerStream{}
			request := testReads().request(words, stream)
			request.Reads = map[string]going.ReadFunc{going.ReadProgress: func(context.Context, json.RawMessage) (going.Read, error) {
				return going.Read{Tables: map[string][]map[string]any{"statuses": {
					{"status": "in_progress", "count": 3},
					{"status": "done", "count": 2},
				}}}, nil
			}}
			if err := answerer.Run(t.Context(), request, stream.emit); err != nil {
				t.Fatalf("Run: %v", err)
			}

			stream.ended(t)
			requests := model.Requests()
			if len(requests) != 3 {
				t.Fatalf("model served %d calls, want the read, the reply and one ask again", len(requests))
			}
			askedAgain(t, requests, map[int]string{2: fmt.Sprintf(going.BlockNumber, 5, "title")})
			// The text frames escape every punctuation byte, the full stop among them.
			if got, want := stream.answer(), strings.ReplaceAll(c.shown, ".", `\.`); got != want {
				t.Errorf("the reader was shown %q as the answer, want %q", got, want)
			}
			final := stream.reported(t).Final
			if final == nil || final.Answer != c.shown || final.Block.Kind != c.kind {
				t.Fatalf("the run reported %+v, want the answer %q beside a block of kind %s", final, c.shown, c.kind)
			}
		})
	}
}

// TestTheShortAnswerBeginsAgainWhereALaterCallGoesBackOnWhatStreamed: the words a model writes as
// its answer beside a read it calls, such as "Calling read_progress for DEMO.", stream as that
// call writes them, and the call after the read writes the answer anew, with the read's counts,
// which does not carry those words on. The check judges that later answer and accepts it, so it
// asks nothing again; the run sends one replace frame as that answer begins, and the reader is
// shown the answer the run accepted alone, never the words the first call left. A later answer
// that carries the earlier words on streams on from them, with no replace frame.
func TestTheShortAnswerBeginsAgainWhereALaterCallGoesBackOnWhatStreamed(t *testing.T) {
	const (
		words  = "Show a chart of the DEMO project's issues by status."
		counts = "DEMO has 3 issues in progress and 2 done."
	)
	chart := goingtest.Block{Kind: going.BlockChart, Title: "DEMO by status",
		Spec: `{"source":"read_progress","params":{"project":"DEMO"},"table":"statuses","x":"status","y":"count"}`}
	read := []goingtest.ToolCall{{ID: "call_read", Name: going.ReadProgress, Arguments: `{"project":"DEMO"}`}}
	for _, c := range []struct {
		name string
		// first is the answer the first call writes beside its read.
		first    string
		replaced bool
	}{
		{name: "words the answer after the read goes back on are replaced", first: "Calling read_progress for DEMO.", replaced: true},
		{name: "words the answer after the read carries on stream on", first: "DEMO has"},
	} {
		t.Run(c.name, func(t *testing.T) {
			model := goingtest.NewModel(t,
				goingtest.Reply{Final: &goingtest.Final{Answer: c.first, Block: chart}, ToolCalls: read, Chunk: 5},
				goingtest.Reply{Final: &goingtest.Final{Answer: counts, Block: chart}, Chunk: 5})
			answerer := testAnswerer(t, model, going.AnswererConfig{})
			stream := &answerStream{}
			request := testReads().request(words, stream)
			request.Reads = map[string]going.ReadFunc{going.ReadProgress: func(context.Context, json.RawMessage) (going.Read, error) {
				return going.Read{Tables: map[string][]map[string]any{"statuses": {
					{"status": "in_progress", "count": 3},
					{"status": "done", "count": 2},
				}}}, nil
			}}
			if err := answerer.Run(t.Context(), request, stream.emit); err != nil {
				t.Fatalf("Run: %v", err)
			}

			stream.ended(t)
			if got := model.Calls(); got != 2 {
				t.Fatalf("model served %d calls, want 2: the read, then the answer the check accepts", got)
			}
			stream.replaced(t, c.replaced)
			// The text frames escape every punctuation byte, the full stop among them.
			if got, want := stream.answer(), strings.ReplaceAll(counts, ".", `\.`); got != want {
				t.Errorf("the reader was shown %q as the answer, want the reply the run accepted alone, %q", got, want)
			}
			outcome := stream.reported(t)
			if outcome.StructuredOutput != going.StructuredOutputAccepted || outcome.Final == nil || outcome.Final.Answer != counts {
				t.Errorf("outcome = %+v, want the reply %q accepted", outcome, counts)
			}
		})
	}
}

// TestTheShortAnswerBeginsAgainWhereAnEarlierCallsWordsReachTheCardAfterItsStep: agentloop gives
// OnStep each model call on the SDK's goroutine and the snapshots that feed the card on one of its
// own, and nothing orders the two, so the words a model call writes as its answer beside a read it
// calls, such as "Calling read_progress for DEMO.", can reach the card after OnStep was given that
// call, and after it was given the call after the read, as where the card's writer is slower than
// the model. The loop here holds every snapshot of the first call until OnStep has been given both
// calls. The run marks where the first call's words end by the call each snapshot is of, so the
// reader is sent one replace frame as the later call's answer begins and then that answer, the one
// the run accepted, and is never left the first call's words.
func TestTheShortAnswerBeginsAgainWhereAnEarlierCallsWordsReachTheCardAfterItsStep(t *testing.T) {
	const (
		words  = "Show a chart of the DEMO project's issues by status."
		counts = "DEMO has 3 issues in progress and 2 done."
	)
	chart := goingtest.Block{Kind: going.BlockChart, Title: "DEMO by status",
		Spec: `{"source":"read_progress","params":{"project":"DEMO"},"table":"statuses","x":"status","y":"count"}`}
	read := []goingtest.ToolCall{{ID: "call_read", Name: going.ReadProgress, Arguments: `{"project":"DEMO"}`}}
	model := goingtest.NewModel(t,
		goingtest.Reply{Final: &goingtest.Final{Answer: "Calling read_progress for DEMO.", Block: chart}, ToolCalls: read, Chunk: 5},
		goingtest.Reply{Final: &goingtest.Final{Answer: counts, Block: chart}, Chunk: 5})
	// stepped is closed once OnStep has been given both model calls, given counts them.
	stepped := make(chan struct{})
	var given atomic.Int32
	loop := func(ctx context.Context, call agentloop.Request) (agentloop.Result, error) {
		onStep, onPartial := call.OnStep, call.OnPartial
		call.OnStep = func(step agentloop.Step) error {
			err := onStep(step)
			if given.Add(1) == 2 {
				close(stepped)
			}
			return err
		}
		if onPartial != nil {
			call.OnPartial = func(modelCall int, snapshot json.RawMessage) error {
				if modelCall == 0 {
					select {
					case <-stepped:
					case <-ctx.Done():
					}
				}
				return onPartial(modelCall, snapshot)
			}
		}
		return agentloop.Run(ctx, call)
	}
	answerer := testAnswerer(t, model, going.AnswererConfig{Loop: loop})
	stream := &answerStream{}
	request := testReads().request(words, stream)
	request.Reads = map[string]going.ReadFunc{going.ReadProgress: func(context.Context, json.RawMessage) (going.Read, error) {
		return going.Read{Tables: map[string][]map[string]any{"statuses": {
			{"status": "in_progress", "count": 3},
			{"status": "done", "count": 2},
		}}}, nil
	}}
	// The run's context ends at the test binary's deadline less the margin, so a run whose
	// OnStep is never given both calls ends there rather than holding the first call's snapshots
	// for good.
	if err := answerer.Run(testwait.Context(t), request, stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}

	stream.ended(t)
	if got, n := model.Calls(), given.Load(); got != 2 || n != 2 {
		t.Fatalf("model served %d calls and OnStep was given %d, want 2 of each: the read, then the answer the check accepts", got, n)
	}
	stream.replaced(t, true)
	// The text frames escape every punctuation byte, the full stop among them.
	if got, want := stream.answer(), strings.ReplaceAll(counts, ".", `\.`); got != want {
		t.Errorf("the reader was shown %q as the answer, want the reply the run accepted alone, %q", got, want)
	}
	outcome := stream.reported(t)
	if outcome.StructuredOutput != going.StructuredOutputAccepted || outcome.Final == nil || outcome.Final.Answer != counts {
		t.Errorf("outcome = %+v, want the reply %q accepted", outcome, counts)
	}
}

// TestTheShortAnswerOfNoAnswerToAChartItsReadHoldsIsAskedToRead: words that ask for a chart name
// the block kind and the reads that fill it, so a reply that says Dispatch holds no answer, draws no
// block and was written before the run made any of those reads is asked once more to make the read
// and answer from it, as such a reply beside a chart whose read the run has not made is. The reader
// is shown the reply with the counts, and no word of the refused one.
func TestTheShortAnswerOfNoAnswerToAChartItsReadHoldsIsAskedToRead(t *testing.T) {
	const (
		words    = "Show a chart of the DEMO project's issues by status."
		noAnswer = "Dispatch holds no answer to the question."
		counts   = "DEMO has 3 issues in progress and 2 done."
	)
	chart := goingtest.Block{Kind: going.BlockChart, Title: "DEMO by status",
		Spec: `{"source":"read_progress","params":{"project":"DEMO"},"table":"statuses","x":"status","y":"count"}`}
	read := goingtest.Reply{ToolCalls: []goingtest.ToolCall{{ID: "call_read", Name: going.ReadProgress, Arguments: `{"project":"DEMO"}`}}}
	model := goingtest.NewModel(t,
		goingtest.Reply{Final: &goingtest.Final{Answer: noAnswer}, Chunk: 5},
		read,
		goingtest.Reply{Final: &goingtest.Final{Answer: counts, Block: chart}, Chunk: 5})
	answerer := testAnswerer(t, model, going.AnswererConfig{})
	stream := &answerStream{}
	request := testReads().request(words, stream)
	reads := 0
	request.Reads = map[string]going.ReadFunc{going.ReadProgress: func(context.Context, json.RawMessage) (going.Read, error) {
		reads++
		return going.Read{Tables: map[string][]map[string]any{"statuses": {
			{"status": "in_progress", "count": 3},
			{"status": "done", "count": 2},
		}}}, nil
	}}
	if err := answerer.Run(t.Context(), request, stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}

	stream.ended(t)
	if got := model.Calls(); got != 3 {
		t.Fatalf("model served %d calls, want 3: a reply of no answer to words that ask for a chart, written before the run made the chart's read, is asked to make that read", got)
	}
	if reads != 1 {
		t.Errorf("the run read the progress %d times, want 1", reads)
	}
	// The text frames escape every punctuation byte, the full stop among them.
	if got, want := stream.text(), strings.ReplaceAll(counts, ".", `\.`); got != want {
		t.Errorf("the reader was shown %q, want the reply with the counts alone, %q", got, want)
	}
}

// TestTheShortAnswerOfNoAnswerBesideNoBlockIsAccepted: where the request holds no read, an answer
// that says Dispatch holds no answer and draws no block is what the rules ask for where the items
// hold none, so the run accepts it at once, with one model call, and the reader is shown it whole
// once its reply ends.
func TestTheShortAnswerOfNoAnswerBesideNoBlockIsAccepted(t *testing.T) {
	const words = "Dispatch holds no answer to that question."
	model := goingtest.NewModel(t, goingtest.Reply{Final: &goingtest.Final{Answer: words}, Chunk: 5})
	answerer := testAnswerer(t, model, going.AnswererConfig{})
	stream := &answerStream{}
	if err := answerer.Run(t.Context(), testReads().request("who owns the broadcast order", stream), stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}

	stream.ended(t)
	if got := model.Calls(); got != 1 {
		t.Fatalf("model served %d calls, want 1: an answer of no answer beside no block is not asked again", got)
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

// TestTheShortAnswerToAChartQuestionEndsWithCountsFromAReadOrItsChart is every way the short
// answer to a chart, a table or a count question can end, as one table: every number the card
// gives is a count or a total a read the run made returned, or a number the question's words write
// on their own - a number inside an issue key, a date or a time, a day or a year written beside a
// month's name among them, is none - or the chart beside it that such a read fills draws it, and
// the card never says that a read goes on, that Dispatch holds no answer, or that a chart, a
// graph, a plot or a table is drawn, or "plotted", where the server draws none. A reply that
// does, or that writes a number neither a read returned nor the question writes, a count after
// one a read returned or a difference the model worked out from two among them, is asked for once
// more, in the same conversation: where the run can make a read that fills the block the words
// ask for, with a sentence that names that read and asks for the answer with the counts it holds,
// and otherwise with one that asks for the answer without a number no read returned and without
// naming a chart. The answer to words that name a chart, a table or a count streams as every
// answer does, so a refused reply's answer has streamed: its stream holds one replace frame,
// which voids it, and the reader is shown the reply the run accepts alone after that frame. An
// answer of no answer beside a chart whose read holds the answer is the first row of
// TestTheShortAnswerIsCheckedAgainstTheReadThatFillsItsBlock, so it is no row here.
func TestTheShortAnswerToAChartQuestionEndsWithCountsFromAReadOrItsChart(t *testing.T) {
	t.Parallel()
	const (
		words = "Show a chart of the DEMO project's issues by status."
		// counts gives two of the counts the progress read below holds, and noCounts none.
		counts   = "DEMO has 8 issues in progress and 10 done."
		noCounts = "The items given hold no counts of DEMO issues by status."
		// card is what a real model wrote for words beside no chart, with counts that match no
		// read: DEMO held 42 issues.
		card = "backlog 4, todo 6, in progress 5, done 3, and cancelled 2. The bar chart draws those five status counts."
	)
	// The sentences each refusal asks again with.
	var (
		countsToRead      = fmt.Sprintf(going.CountsBeforeRead, going.ReadProgress)
		countsWithoutRead = going.CountsWithoutRead
		chartToRead       = fmt.Sprintf(going.ChartBeforeRead, going.ReadProgress)
		chartWithoutRead  = going.ChartWithoutRead
	)
	// progress is DEMO's issues by status, 42 of them, none of whose counts the card gives, with
	// facts beside the table where a row names them.
	progress := func(facts map[string]any) going.Read {
		return going.Read{Facts: facts, Tables: map[string][]map[string]any{"statuses": {
			{"status": "backlog", "count": 14},
			{"status": "todo", "count": 9},
			{"status": "in_progress", "count": 8},
			{"status": "done", "count": 10},
			{"status": "cancelled", "count": 1},
		}}}
	}
	none := goingtest.Block{}
	chart := goingtest.Block{Kind: going.BlockChart, Title: "DEMO by status",
		Spec: `{"source":"read_progress","params":{"project":"DEMO"},"table":"statuses","x":"status","y":"count"}`}
	// A chart's spec takes no series and names no source, so the server draws no block from it.
	unparsed := goingtest.Block{Kind: going.BlockChart, Title: "DEMO by status", Spec: `{"series":[{"name":"issues","points":[8,10]}]}`}
	// A chart of a table the progress read does not hold, which the server drops (Block.Fill).
	unfilled := goingtest.Block{Kind: going.BlockChart, Title: "DEMO by status",
		Spec: `{"source":"read_progress","params":{"project":"DEMO"},"table":"by_status","x":"status","y":"count"}`}
	// A table, which the words do not name, so the server drops it.
	unnamed := goingtest.Block{Kind: going.BlockTable, Title: "DEMO by status",
		Spec: `{"source":"read_progress","params":{"project":"DEMO"},"table":"statuses","columns":["status","count"]}`}
	read := goingtest.Reply{ToolCalls: []goingtest.ToolCall{{ID: "call_read", Name: going.ReadProgress, Arguments: `{"project":"DEMO"}`}}}
	reply := func(answer string, block goingtest.Block) goingtest.Reply {
		return goingtest.Reply{Final: &goingtest.Final{Answer: answer, Block: block}, Chunk: 5}
	}
	for _, c := range []struct {
		name string
		// question is the words asked, words where it is empty.
		question string
		replies  []goingtest.Reply
		// askedAt is the call that asks again, ending with the user message again, or -1 for none.
		askedAt int
		again   string
		answer  string
		// shown is the answer as the reader is shown it, escaped, where it holds punctuation
		// other than a full stop; empty is the answer with each full stop escaped.
		shown string
		// noRead leaves the request no read, so the run can make none.
		noRead bool
		reads  int
		// facts are what the progress read holds beside its table: none where nil.
		facts map[string]any
	}{
		{
			name:    "counts from a read beside the chart it fills, which the answer names, pass",
			replies: []goingtest.Reply{read, reply(counts+" The chart draws them by status.", chart)},
			askedAt: -1,
			answer:  counts + " The chart draws them by status.",
			reads:   1,
		},
		{
			name:    "counts from a read beside no block pass",
			replies: []goingtest.Reply{read, reply(counts, none)},
			askedAt: -1,
			answer:  counts,
			reads:   1,
		},
		{
			name:    "counts no read returned beside the chart, before its read, are asked to read",
			replies: []goingtest.Reply{reply(card, chart), read, reply(counts, chart)},
			askedAt: 1,
			again:   countsToRead,
			answer:  counts,
			reads:   1,
		},
		{
			name:    "counts no read returned beside the chart whose read the run made are asked for that read's (noCountBesideRead)",
			replies: []goingtest.Reply{read, reply("DEMO has 42 issues.", chart), reply(counts, chart)},
			askedAt: 2,
			again:   `Your answer gives none of the counts the question asks for, and the read you made in this run that fills the block you drew, read_progress with {"project":"DEMO"}, holds them: write the answer with the counts that read holds.`,
			answer:  counts,
			reads:   1,
		},
		{
			name:    "the card a real model wrote, counts no read returned beside no block, is asked to read",
			replies: []goingtest.Reply{reply(card, none), read, reply(counts, chart)},
			askedAt: 1,
			again:   countsToRead,
			answer:  counts,
			reads:   1,
		},
		{
			name:    "counts no read returned beside no block, after the read, are asked to read",
			replies: []goingtest.Reply{read, reply("DEMO has 42 issues.", none), reply(counts, none)},
			askedAt: 2,
			again:   countsToRead,
			answer:  counts,
			reads:   1,
		},
		{
			name:    "the chart said to be beside the answer, with no block, is asked to read",
			replies: []goingtest.Reply{read, reply(counts+" The chart is beside this answer.", none), reply(counts, chart)},
			askedAt: 2,
			again:   chartToRead,
			answer:  counts,
			reads:   1,
		},
		{
			name:    "the bar chart said to draw the counts, beside a spec that does not parse, is asked to read",
			replies: []goingtest.Reply{read, reply(counts+" The bar chart draws those two status counts.", unparsed), reply(counts, chart)},
			askedAt: 2,
			again:   chartToRead,
			answer:  counts,
			reads:   1,
		},
		{
			name:    "a chart said to be drawn beside a chart its read cannot fill is asked to read",
			replies: []goingtest.Reply{read, reply(counts+" The chart draws them by status.", unfilled), reply(counts, chart)},
			askedAt: 2,
			again:   chartToRead,
			answer:  counts,
			reads:   1,
		},
		{
			name:    "a table said to list the counts, beside a block of a kind the words do not name, is asked to read",
			replies: []goingtest.Reply{read, reply(counts+" The table lists them by status.", unnamed), reply(counts, chart)},
			askedAt: 2,
			again:   chartToRead,
			answer:  counts,
			reads:   1,
		},
		{
			name:    "counts said to be plotted, with no block, are asked to read",
			replies: []goingtest.Reply{read, reply(counts+" They are plotted by status.", none), reply(counts, chart)},
			askedAt: 2,
			again:   chartToRead,
			answer:  counts,
			reads:   1,
		},
		{
			name:    "words that say a read goes on, beside the chart before its read, give no count and are asked to read (noCountBesideUnread)",
			replies: []goingtest.Reply{reply("The counts are still being read and come once the read ends.", chart), read, reply(counts, chart)},
			askedAt: 1,
			again:   `Your answer gives no count, and the block you drew is filled by read_progress with {"project":"DEMO"}, a read you have not made in this run: call read_progress with those arguments, then write the answer with the counts it holds, or, where it holds none, say so and write block kind none.`,
			answer:  counts,
			reads:   1,
		},
		{
			name:    "counts no read returned, where the run can make no read, are asked for the answer without them",
			replies: []goingtest.Reply{reply("DEMO has 42 issues.", none), reply(noCounts, none)},
			askedAt: 1,
			again:   countsWithoutRead,
			answer:  noCounts,
			noRead:  true,
		},
		{
			name:    "a chart said to be drawn, where the run can make no read, is asked for the answer without it",
			replies: []goingtest.Reply{reply("The chart is beside this answer.", none), reply(noCounts, none)},
			askedAt: 1,
			again:   chartWithoutRead,
			answer:  noCounts,
			noRead:  true,
		},
		{
			name:     "a count a read returned, then one no read returned, to a how-many question streams, is replaced and is asked to read",
			question: "how many issues are in progress in DEMO",
			replies:  []goingtest.Reply{read, reply("DEMO has 8 issues in progress and 30 open.", none), reply("DEMO has 8 issues in progress.", none)},
			askedAt:  2,
			again:    countsToRead,
			answer:   "DEMO has 8 issues in progress.",
			reads:    1,
		},
		{
			name:     "a count a read returned, then one no read returned, to a count question streams, is replaced and is asked to read",
			question: "count the open issues of DEMO",
			replies:  []goingtest.Reply{read, reply("DEMO holds 9 issues to do and 12 in review.", none), reply("DEMO holds 9 issues to do.", none)},
			askedAt:  2,
			again:    countsToRead,
			answer:   "DEMO holds 9 issues to do.",
			reads:    1,
		},
		{
			name:    "a difference of two counts a read returned, which no read returned, is asked to read",
			replies: []goingtest.Reply{read, reply("DEMO has 10 issues done and 8 in progress, 2 more done.", chart), reply(counts, chart)},
			askedAt: 2,
			again:   countsToRead,
			answer:  counts,
			reads:   1,
		},
		{
			name:     "a total the read returned passes",
			question: "how many issues does DEMO hold",
			replies:  []goingtest.Reply{read, reply("DEMO holds 42 issues and 8 of them are in progress.", none)},
			askedAt:  -1,
			answer:   "DEMO holds 42 issues and 8 of them are in progress.",
			reads:    1,
			facts:    map[string]any{"project": "DEMO", "issues": 42, "open_issues": 32},
		},
		{
			name:     "the numbers of an issue key, a date and a time are no counts, and pass",
			question: "how many issues of DEMO are done",
			replies:  []goingtest.Reply{read, reply("DEMO-12 closed on 2026-11-30 at 07:31Z and DEMO has 10 issues done.", none)},
			askedAt:  -1,
			answer:   "DEMO-12 closed on 2026-11-30 at 07:31Z and DEMO has 10 issues done.",
			shown:    `DEMO\-12 closed on 2026\-11\-30 at 07\:31Z and DEMO has 10 issues done\.`,
			reads:    1,
		},
		{
			name:     "a day written beside a month's name is no count, and passes",
			question: "how many events did DEMO have last week",
			replies:  []goingtest.Reply{read, reply("DEMO had 41 events, most in the week of November 23.", none)},
			askedAt:  -1,
			answer:   "DEMO had 41 events, most in the week of November 23.",
			shown:    `DEMO had 41 events\, most in the week of November 23\.`,
			reads:    1,
			facts:    map[string]any{"project": "DEMO", "events": 41},
		},
		{
			name:     "a year written beside a month's name is no count, and passes",
			question: "how many DEMO issues closed last month",
			replies:  []goingtest.Reply{read, reply("12 issues closed in November 2026.", none)},
			askedAt:  -1,
			answer:   "12 issues closed in November 2026.",
			reads:    1,
			facts:    map[string]any{"project": "DEMO", "closed": 12},
		},
		{
			name:     "a number beside no month's name is a count, and one no read returned is asked to read",
			question: "how many events did DEMO have last week",
			replies:  []goingtest.Reply{read, reply("DEMO had 41 events, most in week 23.", none), reply("DEMO had 41 events.", none)},
			askedAt:  2,
			again:    countsToRead,
			answer:   "DEMO had 41 events.",
			reads:    1,
			facts:    map[string]any{"project": "DEMO", "events": 41},
		},
		{
			name:     "a count a read returned beside the question's own 7 passes",
			question: "how many DEMO issues were closed in the last 7 days",
			replies:  []goingtest.Reply{read, reply("DEMO closed 10 issues in the last 7 days.", none)},
			askedAt:  -1,
			answer:   "DEMO closed 10 issues in the last 7 days.",
			reads:    1,
		},
		{
			name:     "beside the question's own 7, a number neither a read returned nor the question writes is asked to read",
			question: "how many DEMO issues were closed in the last 7 days",
			replies:  []goingtest.Reply{read, reply("DEMO closed 10 issues in the last 7 days, 3 of them bugs.", none), reply("DEMO closed 10 issues in the last 7 days.", none)},
			askedAt:  2,
			again:    countsToRead,
			answer:   "DEMO closed 10 issues in the last 7 days.",
			reads:    1,
		},
		{
			name:     "an answer in words alone, with a count no read returned, to words that ask for no chart passes",
			question: "who owns the broadcast order",
			replies:  []goingtest.Reply{reply("DEMO holds 2 open asks on the broadcast order.", none)},
			askedAt:  -1,
			answer:   "DEMO holds 2 open asks on the broadcast order.",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			model := goingtest.NewModel(t, c.replies...)
			answerer := testAnswerer(t, model, going.AnswererConfig{})
			stream := &answerStream{}
			request := testReads().request(cmp.Or(c.question, words), stream)
			reads := 0
			if !c.noRead {
				request.Reads = map[string]going.ReadFunc{going.ReadProgress: func(context.Context, json.RawMessage) (going.Read, error) {
					reads++
					return progress(c.facts), nil
				}}
			}
			if err := answerer.Run(t.Context(), request, stream.emit); err != nil {
				t.Fatalf("Run: %v", err)
			}

			stream.ended(t)
			requests := model.Requests()
			if len(requests) != len(c.replies) {
				t.Fatalf("model served %d calls, want %d", len(requests), len(c.replies))
			}
			if c.askedAt >= 0 {
				messages := requests[c.askedAt].Messages
				if last := messages[len(messages)-1]; last.Role != "user" || last.Content != c.again {
					t.Errorf("the call asked again ends with the %s message %q, want the user message %q", last.Role, last.Content, c.again)
				}
			}
			if reads != c.reads {
				t.Errorf("the run read the progress %d times, want %d", reads, c.reads)
			}
			// A refused reply's answer streamed, so one replace frame voids it, and the reader is
			// shown the reply the run accepted alone after it. The text frames escape every
			// punctuation byte, the full stop among them.
			stream.replaced(t, streamedRefusal(c.replies, c.askedAt))
			if got, want := stream.answer(), cmp.Or(c.shown, strings.ReplaceAll(c.answer, ".", `\.`)); got != want {
				t.Errorf("the reader was shown %q as the answer, want the reply the run accepted alone, %q", got, want)
			}
			outcome := stream.reported(t)
			if outcome.StructuredOutput != going.StructuredOutputAccepted || outcome.Final == nil || outcome.Final.Answer != c.answer {
				t.Errorf("outcome = %+v, want the reply %q accepted", outcome, c.answer)
			}
		})
	}
}

// TestTheShortAnswerReplacesAStreamedAnswerTheCheckRefused: the check holds every reply to its
// rules, whether or not some of its answer has already streamed. To a status question, an answer
// that says Dispatch holds no answer after other words streams, since withheld keeps back only an
// answer that opens with those words; the check refuses it all the same, as an answer written
// before the run made the read that fills the agent status the words ask for
// (noAnswerBeforeRead), and the run sends one replace frame before the model is asked again. The
// reader is then shown the answer the model writes from that read, from its first word, the end
// counts its words alone, and the caller is told that reply. An answer that opens with the
// no-answer words is withheld, so the check refuses a reply none of whose words streamed, and no
// replace frame is sent. Either run stays inside its one ask again and
// contracts.GoingModelCallMax calls.
func TestTheShortAnswerReplacesAStreamedAnswerTheCheckRefused(t *testing.T) {
	t.Parallel()
	const (
		words    = "who is working on DEMO"
		accepted = "Two sessions work on DEMO now."
		shown    = `Two sessions work on DEMO now\.`
	)
	read := goingtest.Reply{ToolCalls: []goingtest.ToolCall{{ID: "call_roster", Name: going.ReadRoster, Arguments: `{}`}}}
	for _, c := range []struct {
		name  string
		first string
		// replaced says the first reply's words streamed, so the run voids them.
		replaced bool
	}{
		{
			name:     "an answer that says Dispatch holds no answer after other words streams, and is replaced",
			first:    "For DEMO, Dispatch holds no answer.",
			replaced: true,
		},
		{
			name:  "an answer that opens with the no-answer words is withheld, and is refused with no replace",
			first: "Dispatch holds no answer for DEMO.",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			model := goingtest.NewModel(t,
				goingtest.Reply{Final: &goingtest.Final{Answer: c.first}, Chunk: 5},
				read,
				goingtest.Reply{Final: &goingtest.Final{Answer: accepted}, Chunk: 5})
			answerer := testAnswerer(t, model, going.AnswererConfig{})
			stream := &answerStream{}
			request := testReads().request(words, stream)
			request.Reads = map[string]going.ReadFunc{going.ReadRoster: func(context.Context, json.RawMessage) (going.Read, error) {
				return going.Read{Tables: map[string][]map[string]any{"sessions": {
					{"session_id": "ses-1", "title": "Ada", "state": "live"},
					{"session_id": "ses-2", "title": "Bo", "state": "live"},
				}}}, nil
			}}
			if err := answerer.Run(t.Context(), request, stream.emit); err != nil {
				t.Fatalf("Run: %v", err)
			}

			stream.ended(t)
			if got := model.Calls(); got != 3 || got > contracts.GoingModelCallMax {
				t.Fatalf("model served %d calls, want 3 within %d: the refused reply, the read and the answer", got, contracts.GoingModelCallMax)
			}
			messages := model.Requests()[1].Messages
			if last := messages[len(messages)-1]; last.Role != "user" || !strings.Contains(last.Content, "which read_roster fills") {
				t.Errorf("the call asked again ends with the %s message %q, want the refusal that names read_roster", last.Role, last.Content)
			}
			names := stream.names()
			stream.replaced(t, c.replaced)
			at := slices.Index(names, contracts.GoingEventReplace)
			// After the replace frame, or from the first frame where there is none: the answer's
			// text frames, then the end.
			after := stream.events[at+1:]
			var text strings.Builder
			for _, event := range after[:len(after)-1] {
				data, ok := event.Data.(going.TextData)
				if !ok {
					t.Fatalf("stream %v holds a %s frame among the answer's text, want text frames alone before the end", names, event.Name)
				}
				text.WriteString(data.Text)
			}
			if got := text.String(); got != shown {
				t.Errorf("the reader was shown %q as the answer, want the answer from the read alone, %q", got, shown)
			}
			if end, ok := after[len(after)-1].Data.(going.EndData); !ok || end.Words != len(strings.Fields(accepted)) {
				t.Errorf("end = %+v, want the %d words of the answer from the read alone", after[len(after)-1].Data, len(strings.Fields(accepted)))
			}
			outcome := stream.reported(t)
			if outcome.StructuredOutput != going.StructuredOutputAccepted || outcome.Final == nil || outcome.Final.Answer != accepted {
				t.Errorf("outcome = %+v, want the reply from the read, %q, accepted", outcome, accepted)
			}
		})
	}
}

// TestTheShortAnswerOfNoAnswerBeforeAnyReadIsAskedToRead: words that name no kind of block, such
// as a question of what an agent is doing, still have their answer in a read the request holds.
// So an answer that says Dispatch holds no answer, beside no block the server draws, written
// before the run called any read while the request holds one, is asked for once more, with a
// sentence that names every read the request holds, in the order a call offers them, and asks for
// the one the question needs, on a call that offers those reads alone and requires one; and so is
// the same answer to words that name a kind no read the request holds fills, beside a block of a
// read it does not hold. The model then makes the read and answers from it, and the reader is
// shown that answer alone: a refused answer that opens with the no-answer words was withheld, and
// one that streamed is voided by a replace frame. The same answer is accepted at once where the
// request holds no read, and once the run has made a read; an answer that says anything else is
// never asked again. Each run stays inside its one ask again and contracts.GoingModelCallMax
// calls.
func TestTheShortAnswerOfNoAnswerBeforeAnyReadIsAskedToRead(t *testing.T) {
	t.Parallel()
	const (
		words    = "what is the planner doing on DEMO"
		noAnswer = "Dispatch holds no answer to the question."
		fromRead = "The planner on DEMO is writing the plan."
		other    = "The plan of DEMO is in review."
	)
	// asked is the refusal, which names the two reads the request holds, the roster first, as a
	// call offers them.
	asked := fmt.Sprintf(going.NoAnswerBeforeAnyRead, going.ReadRoster+" or "+going.ReadProgress)
	none := goingtest.Block{}
	// An agent status, a kind the words do not name, so the server draws no block from it.
	unnamed := goingtest.Block{Kind: going.BlockAgentStatus, Title: "DEMO sessions", Spec: `{"source":"read_roster","params":{}}`}
	// A timeline, which only the delivery read fills, and the request does not hold it.
	unheld := goingtest.Block{Kind: going.BlockTimeline, Title: "DEMO week", Spec: `{"source":"read_delivery","params":{"view":"timeline"}}`}
	roster := goingtest.Reply{ToolCalls: []goingtest.ToolCall{{ID: "call_roster", Name: going.ReadRoster, Arguments: `{}`}}}
	reply := func(answer string, block goingtest.Block) goingtest.Reply {
		return goingtest.Reply{Final: &goingtest.Final{Answer: answer, Block: block}, Chunk: 5}
	}
	for _, c := range []struct {
		name string
		// question is the words asked, words where it is empty.
		question string
		replies  []goingtest.Reply
		// asked says the first reply is refused, so the second call asks again.
		asked bool
		// replaced says the refused reply's words streamed, so the run voids them.
		replaced bool
		answer   string
		// noRead leaves the request no read.
		noRead bool
		reads  int
	}{
		{
			name:    "no answer before any read, opening with the no-answer words, is withheld and asked to read",
			replies: []goingtest.Reply{reply(noAnswer, none), roster, reply(fromRead, none)},
			asked:   true,
			answer:  fromRead,
			reads:   1,
		},
		{
			name:     "no answer after other words, before any read, streams, is replaced and is asked to read",
			replies:  []goingtest.Reply{reply("For DEMO, Dispatch holds no answer.", none), roster, reply(fromRead, none)},
			asked:    true,
			replaced: true,
			answer:   fromRead,
			reads:    1,
		},
		{
			name:    "no answer beside a block of a kind the words do not name, before any read, is asked to read",
			replies: []goingtest.Reply{reply(noAnswer, unnamed), roster, reply(fromRead, none)},
			asked:   true,
			answer:  fromRead,
			reads:   1,
		},
		{
			name:     "no answer to words that name a kind no held read fills, beside a block of a read the request does not hold, before any read, is asked to read",
			question: "show the timeline of the planner on DEMO",
			replies:  []goingtest.Reply{reply(noAnswer, unheld), roster, reply(fromRead, none)},
			asked:    true,
			answer:   fromRead,
			reads:    1,
		},
		{
			name:    "no answer where the request holds no read passes",
			replies: []goingtest.Reply{reply(noAnswer, none)},
			answer:  noAnswer,
			noRead:  true,
		},
		{
			name:    "no answer after the run made a read passes",
			replies: []goingtest.Reply{roster, reply(noAnswer, none)},
			answer:  noAnswer,
			reads:   1,
		},
		{
			name:    "an answer that says something else, before any read, passes",
			replies: []goingtest.Reply{reply(other, none)},
			answer:  other,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			model := goingtest.NewModel(t, c.replies...)
			answerer := testAnswerer(t, model, going.AnswererConfig{})
			stream := &answerStream{}
			request := testReads().request(cmp.Or(c.question, words), stream)
			reads := 0
			if !c.noRead {
				request.Reads = map[string]going.ReadFunc{
					going.ReadRoster: func(context.Context, json.RawMessage) (going.Read, error) {
						reads++
						return going.Read{Tables: map[string][]map[string]any{"sessions": {
							{"session_id": "ses-1", "title": "DEMO planner", "state": "live"},
						}}}, nil
					},
					going.ReadProgress: func(context.Context, json.RawMessage) (going.Read, error) {
						t.Error("the run read the progress, which no reply calls")
						return going.Read{}, nil
					},
				}
			}
			if err := answerer.Run(t.Context(), request, stream.emit); err != nil {
				t.Fatalf("Run: %v", err)
			}

			stream.ended(t)
			requests := model.Requests()
			if len(requests) != len(c.replies) || len(requests) > contracts.GoingModelCallMax {
				t.Fatalf("model served %d calls, want %d within %d", len(requests), len(c.replies), contracts.GoingModelCallMax)
			}
			// The call that asks again ends with the refusal, and no other call ends with one. It
			// offers the two reads the refusal names alone, and requires the model to call one;
			// every other call leaves the tool to the model.
			var again map[int]string
			if c.asked {
				again = map[int]string{1: asked}
			}
			askedAgain(t, requests, again)
			for i, request := range requests {
				want := c.asked && i == 1
				var sent struct {
					ToolChoice any `json:"tool_choice"`
				}
				if err := json.Unmarshal(request.Body, &sent); err != nil {
					t.Fatalf("call %d's body: %v", i+1, err)
				}
				offered := make([]string, len(request.Tools))
				for j, tool := range request.Tools {
					offered[j] = tool.Name
				}
				required := sent.ToolChoice == "required"
				if named := slices.Sorted(slices.Values(offered)); want != required || (want && !slices.Equal(named, []string{going.ReadProgress, going.ReadRoster})) {
					t.Errorf("call %d offered %v with tool_choice %v; want the two named reads alone, one of them required, on the call that asks again alone (asked again: %t)", i+1, named, sent.ToolChoice, c.asked)
				}
			}
			if reads != c.reads {
				t.Errorf("the run read the roster %d times, want %d", reads, c.reads)
			}
			names := stream.names()
			replaces := 0
			if c.replaced {
				replaces = 1
			}
			if got := stream.count(contracts.GoingEventReplace); got != replaces {
				t.Fatalf("stream %v holds %d replace frames, want %d", names, got, replaces)
			}
			// After the replace frame, or from the first frame where there is none, the reader is
			// shown the answer the run accepted alone. The text frames escape every punctuation
			// byte, the full stop among them.
			if got, want := stream.answer(), strings.ReplaceAll(c.answer, ".", `\.`); got != want {
				t.Errorf("the reader was shown %q, want the reply the run accepted alone, %q", got, want)
			}
			outcome := stream.reported(t)
			if outcome.StructuredOutput != going.StructuredOutputAccepted || outcome.Final == nil || outcome.Final.Answer != c.answer {
				t.Errorf("outcome = %+v, want the reply %q accepted", outcome, c.answer)
			}
		})
	}
}

// TestTheShortAnswerOfNoAnswerBesideRowsThatNameTheIssueIsAskedAgain: an answer that says Dispatch
// holds no answer, beside no block the server draws, after a read whose rows name an issue the
// words name by its key, is asked for once more, with a sentence that names that read and that
// key and asks for the answer from those rows, and the answer from the rows is accepted. To words
// that also ask for a table, where the rule of rows of the kind asked refuses the same answer of
// no answer, it is asked with this sentence alone; this sentence invites no answer of no answer,
// so the same answer to it, which the check does not read, is given the server's own sentence in
// its place. The same answer passes where no row names the key the words write, a key that only
// begins with it included, and where the words write no key.
func TestTheShortAnswerOfNoAnswerBesideRowsThatNameTheIssueIsAskedAgain(t *testing.T) {
	t.Parallel()
	const (
		noAnswer = "Dispatch holds no answer to the question."
		fromRows = "The planner session-planner-01 holds the claim on DEMO-7 and is live."
		// unchecked is the server's own sentence, which the reader is given in place of a last
		// reply the server's rules refuse.
		unchecked = going.UncheckedAnswer
	)
	asked := fmt.Sprintf(going.NoAnswerBesideNamedRows, going.ReadRoster, "{}", "DEMO-7")
	roster := goingtest.Reply{ToolCalls: []goingtest.ToolCall{{ID: "call_roster", Name: going.ReadRoster, Arguments: `{}`}}}
	reply := func(answer string) goingtest.Reply {
		return goingtest.Reply{Final: &goingtest.Final{Answer: answer}, Chunk: 5}
	}
	for _, c := range []struct {
		name, words, claims string
		replies             []goingtest.Reply
		asked               bool
		answer              string
	}{
		{
			name:    "rows that name the key the words write are asked to be answered from",
			words:   "what is the planner doing on DEMO-7",
			claims:  "DEMO-7",
			replies: []goingtest.Reply{roster, reply(noAnswer), reply(fromRows)},
			asked:   true,
			answer:  fromRows,
		},
		{
			name:    "rows that name the key, to words that also ask for a table, are asked with this sentence alone",
			words:   "show a table of what the planner is doing on DEMO-7",
			claims:  "DEMO-7",
			replies: []goingtest.Reply{roster, reply(noAnswer), reply(fromRows)},
			asked:   true,
			answer:  fromRows,
		},
		{
			name:    "the same answer of no answer to this sentence, to words that also ask for a table, is given the server's sentence",
			words:   "show a table of what the planner is doing on DEMO-7",
			claims:  "DEMO-7",
			replies: []goingtest.Reply{roster, reply(noAnswer), reply(noAnswer)},
			asked:   true,
			answer:  unchecked,
		},
		{
			name:    "rows that name another issue pass",
			words:   "what is the planner doing on DEMO-7",
			claims:  "DEMO-8",
			replies: []goingtest.Reply{roster, reply(noAnswer)},
			answer:  noAnswer,
		},
		{
			name:    "rows that name a key that begins with the words' key pass",
			words:   "what is the planner doing on DEMO-7",
			claims:  "DEMO-70",
			replies: []goingtest.Reply{roster, reply(noAnswer)},
			answer:  noAnswer,
		},
		{
			name:    "words that write no key pass",
			words:   "what is the planner doing on DEMO",
			claims:  "DEMO-7",
			replies: []goingtest.Reply{roster, reply(noAnswer)},
			answer:  noAnswer,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			model := goingtest.NewModel(t, c.replies...)
			answerer := testAnswerer(t, model, going.AnswererConfig{})
			stream := &answerStream{}
			request := testReads().request(c.words, stream)
			request.Reads = map[string]going.ReadFunc{
				going.ReadRoster: func(context.Context, json.RawMessage) (going.Read, error) {
					return going.Read{Tables: map[string][]map[string]any{"sessions": {
						{"session_id": "session-planner-01", "title": "DEMO planner", "state": "live", "claims": c.claims},
					}}}, nil
				},
			}
			if err := answerer.Run(t.Context(), request, stream.emit); err != nil {
				t.Fatalf("Run: %v", err)
			}

			stream.ended(t)
			requests := model.Requests()
			if len(requests) != len(c.replies) {
				t.Fatalf("model served %d calls, want %d", len(requests), len(c.replies))
			}
			// The call that asks again, the third, ends with the refusal, and no other call ends
			// with one.
			var again map[int]string
			if c.asked {
				again = map[int]string{2: asked}
			}
			askedAgain(t, requests, again)
			outcome := stream.reported(t)
			if outcome.StructuredOutput != going.StructuredOutputAccepted || outcome.Final == nil || outcome.Final.Answer != c.answer {
				t.Errorf("outcome = %+v, want the reply %q accepted", outcome, c.answer)
			}
		})
	}
}

// TestTheShortAnswerOfNoAnswerBesideRowsOfTheKindAskedIsAskedAgain: words that name a chart, a
// table or a count ask for a card the server holds whole, and the system prompt says that a read
// which returned the counts or rows the question asks for holds its answer. So an answer that says
// Dispatch holds no answer, after a read that fills a block of the kind the words name returned a
// row, is asked for once more, with a sentence that names that read and asks for the answer from
// its rows, or, where they hold none, for the same answer again, on a call that is required to
// call no tool. Where the number rule refuses the same reply, for a number no read returned, the
// one sentence holds both, the number rule's first.
//
// A run asks again once. The reply to that ask is the run's last, which the check does not read,
// so once the model has answered the server holds it to the rule of a number no read returned or
// a chart named beside no block, and, unless the ask's sentence invites the answer of no answer,
// to this rule. A sentence invites it where it asks the model, where what it names holds none, to
// say so, as this rule's own does. A reply they pass stands. So the answer of no answer written
// again stands in reply to this rule's sentence: to a chart of the progress, to "how many DEMO
// issues mention the S3 quota?", which the progress's rows do not answer, after other words,
// which stream, and in reply to the sentence that holds both rules'. It stands in reply to each
// other sentence that invites it: one that asks for the read the words' chart or count needs, to
// a chart and to the S3 quota's words; one beside a chart whose read the run had not made, for
// the answer or for a count; one beside a chart its read cannot fill; and the number rule's, which
// asks for a read. So do a count the read returned, and an answer of no answer after a read that
// returned no row, or to words that name no chart, table or count and write no issue key. A reply
// these rules refuse is not asked again: the reader is given the server's own sentence in its
// place, beside no block, after a replace frame where some of that reply had streamed. So are an
// answer of no answer after a sentence that invites none, the controls, which ask for the answer
// from the read beside the chart it fills, or for that read's counts; a number no read returned
// in the reply to an ask whose sentence invites the answer of no answer, this rule's beside no
// block or beside a chart, and the one that asks for the read; a chart that reply names beside no
// block, whose control, the same words beside the chart the read fills, stands; the same number
// written again after the read an ask asked for; and such a number, or an answer of no answer, in
// a reply on the run's last call, which no ask came before and the check does not read either,
// whose control, a count the read returned, stands. The control of the one ask is a run that may
// ask twice (Answerer.SetAskAgain): there the answer of no answer after the number rule's ask is
// asked again, on the run's last call, which offers no tool, and the answer from the read stands.
// Each run stays inside contracts.GoingModelCallMax calls.
func TestTheShortAnswerOfNoAnswerBesideRowsOfTheKindAskedIsAskedAgain(t *testing.T) {
	t.Parallel()
	const (
		chart = "Show a chart of the DEMO project's issues by status."
		// unnamed names no chart, table or count, and writes no issue key.
		unnamed = "where do the DEMO project's issues stand"
		// unanswered asks for a count of what the progress's rows do not hold.
		unanswered = "how many DEMO issues mention the S3 quota?"
		noAnswer   = "Dispatch holds no answer to the question."
		counts     = "DEMO has 8 issues in progress and 10 done."
		// unreturned writes a count the progress read does not return.
		unreturned = "DEMO has 42 issues."
		// noCount gives none of the counts the progress read holds.
		noCount = "DEMO issues by status come from the progress counts."
		// unchecked is the server's own sentence, which the reader is given in place of a last
		// reply the server's rules refuse.
		unchecked = going.UncheckedAnswer
		progress  = `{"project":"DEMO"}`
	)
	// The sentences each refusal asks again with. Every one above besideRead asks the model,
	// where what it names holds none, to say so: it invites the answer of no answer.
	var (
		beforeRead    = fmt.Sprintf(going.NoAnswerBeforeRead, "chart", going.ReadProgress)
		beforeReadS3  = fmt.Sprintf(going.NoAnswerBeforeRead, "metric", going.ReadProgress)
		beforeAnyRead = fmt.Sprintf(going.NoAnswerBeforeAnyRead, going.ReadProgress)
		countsToRead  = fmt.Sprintf(going.CountsBeforeRead, going.ReadProgress)
		besideRows    = fmt.Sprintf(going.NoAnswerBesideKindRows, going.ReadProgress, progress)
		besideUnread  = fmt.Sprintf(going.NoAnswerBesideUnread, going.ReadProgress, progress)
		noCountUnread = fmt.Sprintf(going.NoCountBesideUnread, going.ReadProgress, progress)
		unfilledAsked = fmt.Sprintf(going.NoAnswerBesideUnfilled, going.ReadProgress, progress, `the read holds no table "by_status"`, "statuses")
		// The sentences that invite no answer of no answer: they ask for the answer from the read
		// the run made, or with its counts.
		besideRead  = fmt.Sprintf(going.NoAnswerBesideRead, going.ReadProgress, progress)
		noCountRead = fmt.Sprintf(going.NoCountBesideRead, going.ReadProgress, progress)
	)
	// The chart the progress read fills, which the server would draw beside a reply that stands.
	drawn := goingtest.Block{Kind: going.BlockChart, Title: "DEMO by status",
		Spec: `{"source":"read_progress","params":{"project":"DEMO"},"table":"statuses","x":"status","y":"count"}`}
	// A chart of a table the progress read does not hold, which the server drops (Block.Fill).
	unfilled := goingtest.Block{Kind: going.BlockChart, Title: "DEMO by status",
		Spec: `{"source":"read_progress","params":{"project":"DEMO"},"table":"by_status","x":"status","y":"count"}`}
	read := goingtest.Reply{ToolCalls: []goingtest.ToolCall{{ID: "call_read", Name: going.ReadProgress, Arguments: `{"project":"DEMO"}`}}}
	reply := func(answer string) goingtest.Reply {
		return goingtest.Reply{Final: &goingtest.Final{Answer: answer}, Chunk: 5}
	}
	beside := func(answer string, block goingtest.Block) goingtest.Reply {
		return goingtest.Reply{Final: &goingtest.Final{Answer: answer, Block: block}, Chunk: 5}
	}
	for _, c := range []struct {
		name, words string
		replies     []goingtest.Reply
		// asked is the sentence each call that asks again ends with, by the call's index; no
		// other call ends with one.
		asked  map[int]string
		answer string
		// empty has the progress read return its table with no row.
		empty bool
		// replaces is how many refused replies' words had streamed, each of which the run voids.
		replaces int
		// askAgain is the most times the run may ask again, where it is not 0: a control's 2.
		askAgain int
	}{
		{
			name:    "no answer after the read an ask asked for, with a sentence that invites no answer, stands",
			words:   chart,
			replies: []goingtest.Reply{reply(noAnswer), read, reply(noAnswer)},
			asked:   map[int]string{1: beforeRead},
			answer:  noAnswer,
		},
		{
			name:    "no answer to a count the read's rows do not answer, after the read an ask asked for, stands",
			words:   unanswered,
			replies: []goingtest.Reply{reply(noAnswer), read, reply(noAnswer)},
			asked:   map[int]string{1: beforeReadS3},
			answer:  noAnswer,
		},
		{
			name:     "a number no read returned after the read an ask asked for, with a sentence that invites no answer, is replaced and is given the server's sentence",
			words:    chart,
			replies:  []goingtest.Reply{reply(noAnswer), read, reply(unreturned)},
			asked:    map[int]string{1: beforeRead},
			answer:   unchecked,
			replaces: 1,
		},
		{
			name:    "no answer after the read an ask beside a chart whose read the run had not made asked for stands",
			words:   chart,
			replies: []goingtest.Reply{beside(noAnswer, drawn), read, reply(noAnswer)},
			asked:   map[int]string{1: besideUnread},
			answer:  noAnswer,
		},
		{
			name:     "no answer after the read an ask for a count beside a chart whose read the run had not made asked for stands",
			words:    chart,
			replies:  []goingtest.Reply{beside(noCount, drawn), read, reply(noAnswer)},
			asked:    map[int]string{1: noCountUnread},
			answer:   noAnswer,
			replaces: 1,
		},
		{
			name:    "no answer after an ask beside a chart its read cannot fill stands",
			words:   chart,
			replies: []goingtest.Reply{read, beside(noAnswer, unfilled), reply(noAnswer)},
			asked:   map[int]string{2: unfilledAsked},
			answer:  noAnswer,
		},
		{
			name:    "control: no answer after an ask beside a chart its read fills, which invites none, is given the server's sentence",
			words:   chart,
			replies: []goingtest.Reply{read, beside(noAnswer, drawn), reply(noAnswer)},
			asked:   map[int]string{2: besideRead},
			answer:  unchecked,
		},
		{
			name:     "control: no answer after an ask for the counts of a chart's read, which invites none, is given the server's sentence",
			words:    chart,
			replies:  []goingtest.Reply{read, beside(noCount, drawn), reply(noAnswer)},
			asked:    map[int]string{2: noCountRead},
			answer:   unchecked,
			replaces: 1,
		},
		{
			name:    "no answer after the read an earlier refusal asked for stands where the read returned no row",
			words:   chart,
			replies: []goingtest.Reply{reply(noAnswer), read, reply(noAnswer)},
			asked:   map[int]string{1: beforeRead},
			answer:  noAnswer,
			empty:   true,
		},
		{
			name:    "no answer after the read an earlier refusal asked for stands to words that name no chart, table or count",
			words:   unnamed,
			replies: []goingtest.Reply{reply(noAnswer), read, reply(noAnswer)},
			asked:   map[int]string{1: beforeAnyRead},
			answer:  noAnswer,
		},
		{
			name:    "no answer right after the read is asked again once, and the same answer to that stands",
			words:   chart,
			replies: []goingtest.Reply{read, reply(noAnswer), reply(noAnswer)},
			asked:   map[int]string{2: besideRows},
			answer:  noAnswer,
		},
		{
			name:    "no answer to a count the read's rows do not answer is asked again once, and the same answer to that stands",
			words:   unanswered,
			replies: []goingtest.Reply{read, reply(noAnswer), reply(noAnswer)},
			asked:   map[int]string{2: besideRows},
			answer:  noAnswer,
		},
		{
			name:    "no answer after other words, in the reply to the rule's sentence, streams and stands",
			words:   unanswered,
			replies: []goingtest.Reply{read, reply(noAnswer), reply("For DEMO, Dispatch holds no answer.")},
			asked:   map[int]string{2: besideRows},
			answer:  "For DEMO, Dispatch holds no answer.",
		},
		{
			name:     "a number no read returned, in the reply to the rule's sentence, is not asked again: it is replaced and is given the server's sentence",
			words:    unanswered,
			replies:  []goingtest.Reply{read, reply(noAnswer), reply(unreturned)},
			asked:    map[int]string{2: besideRows},
			answer:   unchecked,
			replaces: 1,
		},
		{
			name:     "a number no read returned beside a chart, in the reply to the rule's sentence, is given the server's sentence beside no block",
			words:    chart,
			replies:  []goingtest.Reply{read, reply(noAnswer), beside(unreturned, drawn)},
			asked:    map[int]string{2: besideRows},
			answer:   unchecked,
			replaces: 1,
		},
		{
			name:    "control: a count the read returned, in the reply to the rule's sentence, stands",
			words:   unanswered,
			replies: []goingtest.Reply{read, reply(noAnswer), reply(counts)},
			asked:   map[int]string{2: besideRows},
			answer:  counts,
		},
		{
			name:     "a chart named beside no block, in the reply to the rule's sentence, is replaced and is given the server's sentence",
			words:    chart,
			replies:  []goingtest.Reply{read, reply(noAnswer), reply(counts + " The chart draws them by status.")},
			asked:    map[int]string{2: besideRows},
			answer:   unchecked,
			replaces: 1,
		},
		{
			name:    "control: the same words beside the chart the read fills, in the reply to the rule's sentence, stand",
			words:   chart,
			replies: []goingtest.Reply{read, reply(noAnswer), beside(counts+" The chart draws them by status.", drawn)},
			asked:   map[int]string{2: besideRows},
			answer:  counts + " The chart draws them by status.",
		},
		{
			name:     "a number no read returned is asked to read once, and the same number after the read is replaced and is given the server's sentence",
			words:    chart,
			replies:  []goingtest.Reply{reply(unreturned), read, reply(unreturned)},
			asked:    map[int]string{1: countsToRead},
			answer:   unchecked,
			replaces: 2,
		},
		{
			name:     "a reply the number rule refused, then no answer, is asked once: the no answer, which the number rule's sentence invites, is not asked again and stands",
			words:    chart,
			replies:  []goingtest.Reply{read, reply(unreturned), reply(noAnswer)},
			asked:    map[int]string{2: countsToRead},
			answer:   noAnswer,
			replaces: 1,
		},
		{
			name:     "control: a run that may ask twice asks that second reply again, on its last call, and the answer from the read stands",
			words:    chart,
			replies:  []goingtest.Reply{read, reply(unreturned), reply(noAnswer), reply(counts)},
			asked:    map[int]string{2: countsToRead, 3: besideRows},
			answer:   counts,
			replaces: 1,
			askAgain: 2,
		},
		{
			name:    "a reply the number rule and the rule of rows both refuse is asked once, with both sentences, the number rule's first",
			words:   chart,
			replies: []goingtest.Reply{read, reply("Dispatch holds no answer for the 42 DEMO issues."), reply(counts)},
			asked:   map[int]string{2: countsToRead + " " + besideRows},
			answer:  counts,
		},
		{
			name:    "no answer in reply to the sentence that holds both rules' stands",
			words:   chart,
			replies: []goingtest.Reply{read, reply("Dispatch holds no answer for the 42 DEMO issues."), reply(noAnswer)},
			asked:   map[int]string{2: countsToRead + " " + besideRows},
			answer:  noAnswer,
		},
		{
			name:     "a number no read returned in a reply on the run's last call, which no ask came before, is replaced and is given the server's sentence",
			words:    chart,
			replies:  []goingtest.Reply{read, searchCall("call_1", "DEMO issues"), searchCall("call_2", "DEMO status"), reply(unreturned)},
			answer:   unchecked,
			replaces: 1,
		},
		{
			name:    "no answer in a reply on the run's last call, which no ask came before, is given the server's sentence",
			words:   chart,
			replies: []goingtest.Reply{read, searchCall("call_1", "DEMO issues"), searchCall("call_2", "DEMO status"), reply(noAnswer)},
			answer:  unchecked,
		},
		{
			name:    "control: a count the read returned in a reply on the run's last call stands",
			words:   chart,
			replies: []goingtest.Reply{read, searchCall("call_1", "DEMO issues"), searchCall("call_2", "DEMO status"), reply(counts)},
			answer:  counts,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			model := goingtest.NewModel(t, c.replies...)
			answerer := testAnswerer(t, model, going.AnswererConfig{})
			if c.askAgain != 0 {
				answerer.SetAskAgain(c.askAgain)
			}
			stream := &answerStream{}
			request := testReads().request(c.words, stream)
			reads := 0
			request.Reads = map[string]going.ReadFunc{going.ReadProgress: func(context.Context, json.RawMessage) (going.Read, error) {
				reads++
				if c.empty {
					return going.Read{Tables: map[string][]map[string]any{"statuses": {}}}, nil
				}
				return going.Read{Tables: map[string][]map[string]any{"statuses": {
					{"status": "in_progress", "count": 8},
					{"status": "done", "count": 10},
				}}}, nil
			}}
			if err := answerer.Run(t.Context(), request, stream.emit); err != nil {
				t.Fatalf("Run: %v", err)
			}

			stream.ended(t)
			requests := model.Requests()
			if len(requests) != len(c.replies) || len(requests) > contracts.GoingModelCallMax {
				t.Fatalf("model served %d calls, want %d within %d", len(requests), len(c.replies), contracts.GoingModelCallMax)
			}
			askedAgain(t, requests, c.asked)
			for i, request := range requests {
				if !strings.HasSuffix(c.asked[i], besideRows) {
					continue
				}
				// The sentence asks for no read, so the call that answers it is required to call
				// no tool, and the run's last call offers none.
				if got := chosenTool(t, request); got != "" {
					t.Errorf("call %d's tool choice names %q, want none", i+1, got)
				}
				var sent struct {
					ToolChoice any `json:"tool_choice"`
				}
				if err := json.Unmarshal(request.Body, &sent); err != nil {
					t.Fatalf("call %d's body: %v", i+1, err)
				}
				if i == contracts.GoingModelCallMax-1 && sent.ToolChoice != "none" {
					t.Errorf("call %d's tool_choice is %v, want none: it is the run's last", i+1, sent.ToolChoice)
				}
			}
			if reads != 1 {
				t.Errorf("the run read the progress %d times, want 1", reads)
			}
			stream.replaces(t, c.replaces)
			if got, want := stream.answer(), shownAs(c.answer); got != want {
				t.Errorf("the reader was shown %q as the answer, want the answer the run ended with alone, %q", got, want)
			}
			outcome := stream.reported(t)
			if outcome.StructuredOutput != going.StructuredOutputAccepted || outcome.Final == nil || outcome.Final.Answer != c.answer {
				t.Fatalf("outcome = %+v, want the answer %q accepted", outcome, c.answer)
			}
			if none := (going.FinalBlock{Kind: going.BlockNone}); c.answer == unchecked && outcome.Final.Block != none {
				t.Errorf("the outcome's block is %+v, want none beside the server's sentence", outcome.Final.Block)
			}
		})
	}
}

// TestTheShortAnswerRestsOnTheReadThatBacksIt: an answer that writes a count a read of the run
// returned, or an issue key the read's rows name, rests on that read, so the stream names the
// read's page as an item of its own after the answer's text, and the end counts it; the card
// then links it and does not say the answer rests on no source. An answer that says Dispatch
// holds no answer, which after a read that returned rows to a count question is asked for once
// more and stands the second time, one that writes nothing a read returned, one whose count stands
// past the cut, which the reader is not given, and one backed by a read with no page name no page.
func TestTheShortAnswerRestsOnTheReadThatBacksIt(t *testing.T) {
	t.Parallel()
	progressPage := going.Hit{Kind: "project", ID: "DEMO", Title: "DEMO progress", Href: "/projects/DEMO"}
	agentsPage := going.Hit{Kind: "page", ID: "agents", Title: "Agents", Href: "/agents"}
	progress := func(page going.Hit) going.ReadFunc {
		return func(context.Context, json.RawMessage) (going.Read, error) {
			return going.Read{Tables: map[string][]map[string]any{"statuses": {
				{"status": "todo", "count": 9},
				{"status": "in_progress", "count": 8},
			}}, Page: page}, nil
		}
	}
	roster := func(context.Context, json.RawMessage) (going.Read, error) {
		return going.Read{Tables: map[string][]map[string]any{"sessions": {
			{"session_id": "session-planner-01", "title": "DEMO planner", "state": "live", "claims": []map[string]any{{"issue": "DEMO-7"}}},
		}}, Page: agentsPage}, nil
	}
	readProgress := goingtest.Reply{ToolCalls: []goingtest.ToolCall{{ID: "call_progress", Name: going.ReadProgress, Arguments: `{"project":"DEMO"}`}}}
	readRoster := goingtest.Reply{ToolCalls: []goingtest.ToolCall{{ID: "call_roster", Name: going.ReadRoster, Arguments: `{}`}}}
	reply := func(answer string) goingtest.Reply {
		return goingtest.Reply{Final: &goingtest.Final{Answer: answer}, Chunk: 5}
	}
	for _, c := range []struct {
		name, words string
		reads       map[string]going.ReadFunc
		replies     []goingtest.Reply
		// pages are the items the stream names after the answer's text.
		pages []going.Hit
	}{
		{
			name:    "a count a read returned rests on that read's page",
			words:   "how many DEMO issues are in progress",
			reads:   map[string]going.ReadFunc{going.ReadProgress: progress(progressPage)},
			replies: []goingtest.Reply{readProgress, reply("8 DEMO issues are in progress.")},
			pages:   []going.Hit{progressPage},
		},
		{
			name:    "an issue key the read's rows name rests on that read's page",
			words:   "what is the planner doing on DEMO-7",
			reads:   map[string]going.ReadFunc{going.ReadRoster: roster},
			replies: []goingtest.Reply{readRoster, reply("The planner session-planner-01 holds the claim on DEMO-7 and is live.")},
			pages:   []going.Hit{agentsPage},
		},
		{
			// The read returned rows of the count the words ask for, so the first answer of no
			// answer is asked again, and the same answer to that stands.
			name:    "an answer that says Dispatch holds no answer rests on no read",
			words:   "how many DEMO issues are in progress",
			reads:   map[string]going.ReadFunc{going.ReadProgress: progress(progressPage)},
			replies: []goingtest.Reply{readProgress, reply("Dispatch holds no answer to the question."), reply("Dispatch holds no answer to the question.")},
		},
		{
			name:    "an answer that writes nothing a read returned rests on no read",
			words:   "who owns the broadcast order",
			reads:   map[string]going.ReadFunc{going.ReadProgress: progress(progressPage)},
			replies: []goingtest.Reply{readProgress, reply("Nobody owns the broadcast order yet.")},
		},
		{
			name:    "a count past the cut rests on no read",
			words:   "how many DEMO issues are in progress",
			reads:   map[string]going.ReadFunc{going.ReadProgress: progress(progressPage)},
			replies: []goingtest.Reply{readProgress, reply(strings.Repeat("issues ", contracts.GoingAnswerWordMax) + "8 DEMO issues are in progress.")},
		},
		{
			name:    "a read with no page names none",
			words:   "how many DEMO issues are in progress",
			reads:   map[string]going.ReadFunc{going.ReadProgress: progress(going.Hit{})},
			replies: []goingtest.Reply{readProgress, reply("8 DEMO issues are in progress.")},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			model := goingtest.NewModel(t, c.replies...)
			answerer := testAnswerer(t, model, going.AnswererConfig{})
			stream := &answerStream{}
			request := testReads().request(c.words, stream)
			request.Reads = c.reads
			if err := answerer.Run(t.Context(), request, stream.emit); err != nil {
				t.Fatalf("Run: %v", err)
			}

			stream.ended(t)
			if got := len(model.Requests()); got != len(c.replies) {
				t.Fatalf("model served %d calls, want %d, one for each reply", got, len(c.replies))
			}
			names := stream.names()
			lastText := -1
			for i, name := range names {
				if name == contracts.GoingEventText {
					lastText = i
				}
			}
			var items []going.Event
			for i, event := range stream.events {
				if event.Name != contracts.GoingEventItem {
					continue
				}
				if i < lastText {
					t.Errorf("stream %v names an item before the answer's last text frame", names)
				}
				items = append(items, event)
			}
			want := make([]going.Event, 0, len(c.pages))
			for _, page := range c.pages {
				want = append(want, going.Item(page))
			}
			if !slices.Equal(items, want) {
				t.Errorf("the stream names the items %+v, want the pages %+v", items, want)
			}
			if end := stream.terminal(t).Data.(going.EndData); end.Items != len(c.pages) {
				t.Errorf("end = %+v, want %d items, the pages the answer rests on", end, len(c.pages))
			}
		})
	}
}

// TestTheShortAnswerLinksOnlyTheIssuesAReadGives: a read that gives an issue as an item, such as
// the issue a claim the roster names, lets the answer link it, so the link reaches the reader as
// an item frame and nothing of it is dropped. A key the read's rows name without an item, as of an
// issue its author cannot read, is no item: the answer's link to it is dropped, and the stream says
// so.
func TestTheShortAnswerLinksOnlyTheIssuesAReadGives(t *testing.T) {
	t.Parallel()
	const answer = "The planner holds the claim on [DEMO-7](/issues/DEMO-7) and is live."
	demo7 := going.Hit{Kind: "issue", ID: "DEMO-7", Title: "DEMO-7", Href: "/issues/DEMO-7"}
	roster := func(items []going.Hit) going.ReadFunc {
		return func(context.Context, json.RawMessage) (going.Read, error) {
			return going.Read{Items: items, Tables: map[string][]map[string]any{"sessions": {
				{"session_id": "session-planner-01", "title": "DEMO planner", "state": "live", "claims": []map[string]any{{"issue": "DEMO-7"}}},
			}}}, nil
		}
	}
	for _, c := range []struct {
		name  string
		items []going.Hit
		kept  bool
	}{
		{name: "an issue the read gives as an item is linked", items: []going.Hit{demo7}, kept: true},
		{name: "an issue the read's rows name with no item is dropped"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			model := goingtest.NewModel(t,
				goingtest.Reply{ToolCalls: []goingtest.ToolCall{{ID: "call_roster", Name: going.ReadRoster, Arguments: `{}`}}},
				goingtest.Reply{Final: &goingtest.Final{Answer: answer}, Chunk: 5},
			)
			answerer := testAnswerer(t, model, going.AnswererConfig{})
			stream := &answerStream{}
			request := testReads().request("what is the planner doing", stream)
			request.Reads = map[string]going.ReadFunc{going.ReadRoster: roster(c.items)}
			if err := answerer.Run(t.Context(), request, stream.emit); err != nil {
				t.Fatalf("Run: %v", err)
			}

			stream.ended(t)
			linked := slices.ContainsFunc(stream.events, func(event going.Event) bool {
				item, ok := event.Data.(going.ItemData)
				return ok && item == going.ItemData{Kind: "issue", ID: "DEMO-7", Href: "/issues/DEMO-7", Title: "DEMO-7"}
			})
			if changed := stream.count(contracts.GoingEventChanged); linked != c.kept || (changed == 0) != c.kept {
				t.Errorf("stream %v links DEMO-7: %t, with %d changed frames; want the link kept and no change: %t", stream.names(), linked, changed, c.kept)
			}
			// The text frames escape every punctuation byte, the hyphen among them.
			if got := stream.text(); !strings.Contains(got, `DEMO\-7`) {
				t.Errorf("the reader was shown %q, want the link's text DEMO-7 either way", got)
			}
		})
	}
}

// TestTheShortAnswerOfNoTextBeforeAnySearchIsAskedToSearch: an answer that says Dispatch holds no
// text of something - the planner's comment in three wordings, and a sentence of each form in
// which Dispatch is the subject of a denied hold or have, whatever text it says Dispatch lacks -
// after a read of the roster alone, which returns no such text, is asked for once more, with a
// sentence that names the search and the issue the words name, on a call that must make that
// search; the model searches and answers from what it found. A word such as "planner" in what
// the answer says Dispatch lacks makes it no claim about sessions, which the roster would cover.
// So is one that also writes the no-answer words, as that rule comes first. Each answer after a
// search of the run's own stands.
func TestTheShortAnswerOfNoTextBeforeAnySearchIsAskedToSearch(t *testing.T) {
	t.Parallel()
	const (
		words      = "what is the planner doing on DEMO-7"
		fromSearch = "The planner reports on DEMO-7: writing the plan, three tasks, about half done."
	)
	asked := fmt.Sprintf(going.NoTextBeforeSearch, contracts.GoingSearchTool, "DEMO-7")
	roster := goingtest.Reply{ToolCalls: []goingtest.ToolCall{{ID: "call_roster", Name: going.ReadRoster, Arguments: `{}`}}}
	search := goingtest.Reply{ToolCalls: []goingtest.ToolCall{{ID: "call_search", Name: contracts.GoingSearchTool, Arguments: `{"q":"DEMO-7"}`}}}
	reply := func(answer string) goingtest.Reply {
		return goingtest.Reply{Final: &goingtest.Final{Answer: answer}, Chunk: 5}
	}
	type row struct {
		name    string
		replies []goingtest.Reply
		asked   bool
		answer  string
	}
	var rows []row
	// The planner's comment in three wordings, then each form of the claim, in any case, the
	// first among them the claim that Dispatch holds no further report of that comment.
	for _, wording := range []string{
		"The planner holds the claim on DEMO-7 and is live; Dispatch holds no words from that comment.",
		"The planner is live on DEMO-7. Dispatch holds no comment text for what it reported there.",
		"The planner's last activity is a comment on DEMO-7, and Dispatch holds no text of what that comment reported.",
		"The planner's last activity is a comment on DEMO-7. Dispatch holds no further report of what that comment says.",
		"The planner is live on DEMO-7, and Dispatch has no account of what it posted there.",
		"The planner commented on DEMO-7, but Dispatch does not hold what that comment says.",
		"The planner commented on DEMO-7, but Dispatch doesn't hold what that comment says.",
		"The planner commented on DEMO-7, but Dispatch doesn’t hold what that comment says.",
		"The planner commented on DEMO-7; Dispatch does not have the update it posted.",
		"The planner commented on DEMO-7; Dispatch doesn't have the update it posted.",
		"The planner is live on DEMO-7. Dispatch holds nothing of what it reported there.",
		"The planner is live on DEMO-7. Dispatch has nothing on what it reported there.",
		"The planner is live on DEMO-7. Dispatch holds none of what it reported there.",
		"The planner is live on DEMO-7, and Dispatch currently holds no summary of its comment.",
		"The planner is live on DEMO-7, and Dispatch itself has no copy of its comment.",
		"The planner is live on DEMO-7. DISPATCH HOLDS NO NOTE OF WHAT IT REPORTED THERE.",
	} {
		rows = append(rows,
			row{name: "asked to search: " + wording, replies: []goingtest.Reply{roster, reply(wording), search, reply(fromSearch)}, asked: true, answer: fromSearch},
			row{name: "after a search of the run's own the answer stands: " + wording, replies: []goingtest.Reply{roster, search, reply(wording)}, answer: wording})
	}
	// The no-answer words beside such a claim, which the roster's rows naming DEMO-7 would refuse
	// with another sentence were this rule not the first.
	both := "Dispatch holds no answer, and Dispatch has no copy of what the planner reported on DEMO-7."
	rows = append(rows, row{name: "asked to search: " + both, replies: []goingtest.Reply{roster, reply(both), search, reply(fromSearch)}, asked: true, answer: fromSearch})
	for _, c := range rows {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			model := goingtest.NewModel(t, c.replies...)
			answerer := testAnswerer(t, model, going.AnswererConfig{})
			stream := &answerStream{}
			request := testReads().request(words, stream)
			request.Reads = map[string]going.ReadFunc{going.ReadRoster: func(context.Context, json.RawMessage) (going.Read, error) {
				return going.Read{Tables: map[string][]map[string]any{"sessions": {
					{"session_id": "session-planner-01", "title": "DEMO planner", "state": "live", "last_activity_issue": "DEMO-7", "last_activity_type": "comment.created"},
				}}}, nil
			}}
			if err := answerer.Run(t.Context(), request, stream.emit); err != nil {
				t.Fatalf("Run: %v", err)
			}

			stream.ended(t)
			requests := model.Requests()
			if len(requests) != len(c.replies) || len(requests) > contracts.GoingModelCallMax {
				t.Fatalf("model served %d calls, want %d within %d", len(requests), len(c.replies), contracts.GoingModelCallMax)
			}
			// The call that asks again, the third, ends with the refusal and names the search as
			// its tool choice; no other call ends with a refusal.
			var again map[int]string
			if c.asked {
				again = map[int]string{2: asked}
			}
			askedAgain(t, requests, again)
			for i, request := range requests {
				want := c.asked && i == 2
				var sent struct {
					ToolChoice any `json:"tool_choice"`
				}
				if err := json.Unmarshal(request.Body, &sent); err != nil {
					t.Fatalf("call %d's body: %v", i+1, err)
				}
				choice := map[string]any{"type": "function", "function": map[string]any{"name": contracts.GoingSearchTool}}
				if required := reflect.DeepEqual(sent.ToolChoice, choice); required != want {
					t.Errorf("call %d's tool_choice %v; want the search required on the call that asks again alone (asked again: %t)", i+1, sent.ToolChoice, c.asked)
				}
			}
			outcome := stream.reported(t)
			if outcome.StructuredOutput != going.StructuredOutputAccepted || outcome.Final == nil || outcome.Final.Answer != c.answer {
				t.Errorf("outcome = %+v, want the reply %q accepted", outcome, c.answer)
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

// chosenTool is the tool a call's tool_choice requires by its name, or empty where it names none:
// a tool_choice that is a word, such as "auto" or "none", or none at all.
func chosenTool(t *testing.T, request goingtest.ReceivedRequest) string {
	t.Helper()
	var sent struct {
		ToolChoice json.RawMessage `json:"tool_choice"`
	}
	if err := json.Unmarshal(request.Body, &sent); err != nil {
		t.Fatalf("the call's body: %v", err)
	}
	var named struct {
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	_ = json.Unmarshal(sent.ToolChoice, &named)
	return named.Function.Name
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

// TestTheShortAnswerOfWhatDispatchLacksStandsOnlyWhereAReadCoversIt: an answer that says Dispatch
// holds none of something stands only where a read of the run covers what it says Dispatch lacks,
// and a read covers only what it returns. read_progress returns a project's issues, each by its
// key, its title and its status, so "Dispatch holds no DEMO issues in testing." stands after a
// read that returned none in testing; the roster returns the sessions and the claims each holds,
// so "Dispatch has no session that claims DEMO-9" stands after it. No read a run may call returns
// the blocks and blocked_by links between issues, so "Dispatch holds no blocked issues in DEMO."
// after read_progress alone is asked for once more, with a sentence that names the read that
// returns those links, says the run can make none, and asks for the answer that the question
// needs the full answer, which reads them, rather than that Dispatch holds no answer: Dispatch
// holds those links. That answer stands. Where the run made no read that covers
// what such an answer lacks, it is asked to make the one that does, on a call that must make it:
// read_progress returns no comment's text, so a claim of a comment's text after it alone is
// asked to search. A denial whose head noun names a role is one of sessions, as one whose head
// noun is a session noun is: "Dispatch holds no implementer on DEMO-30." after read_progress
// alone is asked to read the roster, and stands after it; its control, "Dispatch holds no
// implementer's report on DEMO-30.", whose head noun is "report", is asked to search. A reply that
// writes such a claim of sessions beside the no-answer words, to words that ask for a chart, after
// read_progress returned rows, is refused by the rule of such rows too: it is asked once, with
// the roster's sentence and then that rule's, on a call that must still read the roster. Each of
// these sentences that asks for a read, the roster, the progress or a search, asks the model,
// where what it reads holds none, to say so: to words that ask for a chart or a table, after a
// read that returned rows of such a block, the answer of no answer in reply to it stands.
func TestTheShortAnswerOfWhatDispatchLacksStandsOnlyWhereAReadCoversIt(t *testing.T) {
	t.Parallel()
	const (
		inTesting  = "Dispatch holds no DEMO issues in testing."
		blocked    = "Dispatch holds no blocked issues in DEMO."
		unclaimed  = "Dispatch has no session that claims DEMO-9"
		noReport   = "Dispatch holds no report of what the planner said on DEMO-7."
		fullAnswer = "This needs the full answer, which reads the issues' links."
		fromSearch = "The planner said on DEMO-7 that the plan is half done."
		noAnswer   = "Dispatch holds no answer to the question."
		// A denial whose head noun names a role, and its control, whose head noun is "report".
		noImplementer       = "Dispatch holds no implementer on DEMO-30."
		noImplementerReport = "Dispatch holds no implementer's report on DEMO-30."
		implementerSaid     = "The implementer said on DEMO-30 that the route is half done."
	)
	// The sentences each refusal asks again with.
	var (
		linksAsked    = going.NoLinkRead
		rosterAsked   = fmt.Sprintf(going.NoSessionBeforeRead, going.ReadRoster)
		progressAsked = fmt.Sprintf(going.NoIssueBeforeRead, going.ReadProgress)
		searchAsked   = fmt.Sprintf(going.NoTextBeforeSearch, contracts.GoingSearchTool, "DEMO-7")
		search30Asked = fmt.Sprintf(going.NoTextBeforeSearch, contracts.GoingSearchTool, "DEMO-30")
		rowsAsked     = fmt.Sprintf(going.NoAnswerBesideKindRows, going.ReadProgress, `{"project":"DEMO"}`)
	)
	progress := goingtest.Reply{ToolCalls: []goingtest.ToolCall{{ID: "call_progress", Name: going.ReadProgress, Arguments: `{"project":"DEMO"}`}}}
	roster := goingtest.Reply{ToolCalls: []goingtest.ToolCall{{ID: "call_roster", Name: going.ReadRoster, Arguments: `{}`}}}
	search := goingtest.Reply{ToolCalls: []goingtest.ToolCall{{ID: "call_search", Name: contracts.GoingSearchTool, Arguments: `{"q":"DEMO-7"}`}}}
	search30 := goingtest.Reply{ToolCalls: []goingtest.ToolCall{{ID: "call_search", Name: contracts.GoingSearchTool, Arguments: `{"q":"DEMO-30"}`}}}
	reply := func(answer string) goingtest.Reply {
		return goingtest.Reply{Final: &goingtest.Final{Answer: answer}, Chunk: 5}
	}
	for _, c := range []struct {
		name, words string
		replies     []goingtest.Reply
		// askedAt is the call that asks again, which ends with again, or -1 for none; tool is the
		// read that call's tool choice requires, or empty for none.
		askedAt            int
		again, tool, final string
	}{
		{
			name:    "issues in a status read_progress returned none in stand after it",
			words:   "which DEMO issues are in testing",
			replies: []goingtest.Reply{progress, reply(inTesting)},
			askedAt: -1,
			final:   inTesting,
		},
		{
			name:    "blocked issues after read_progress alone are asked to say the full answer is needed, which stands",
			words:   "how many blocked issues are in DEMO?",
			replies: []goingtest.Reply{progress, reply(blocked), reply(fullAnswer)},
			askedAt: 2,
			again:   linksAsked,
			final:   fullAnswer,
		},
		{
			name:    "no session that claims an issue stands after the roster",
			words:   "who works on DEMO-9",
			replies: []goingtest.Reply{roster, reply(unclaimed)},
			askedAt: -1,
			final:   unclaimed,
		},
		{
			name:    "no session that claims an issue, before any read, is asked to read the roster",
			words:   "who works on DEMO-9",
			replies: []goingtest.Reply{reply(unclaimed), roster, reply(unclaimed)},
			askedAt: 1,
			again:   rosterAsked,
			tool:    going.ReadRoster,
			final:   unclaimed,
		},
		{
			name:    "no session that claims an issue, after read_progress alone, is asked to read the roster",
			words:   "who works on DEMO-9",
			replies: []goingtest.Reply{progress, reply(unclaimed), roster, reply(unclaimed)},
			askedAt: 2,
			again:   rosterAsked,
			tool:    going.ReadRoster,
			final:   unclaimed,
		},
		{
			name:    "no implementer on an issue, after read_progress alone, is asked to read the roster",
			words:   "what is the implementer doing on DEMO-30",
			replies: []goingtest.Reply{progress, reply(noImplementer), roster, reply(noImplementer)},
			askedAt: 2,
			again:   rosterAsked,
			tool:    going.ReadRoster,
			final:   noImplementer,
		},
		{
			name:    "no implementer's report on an issue, after read_progress alone, is asked to search",
			words:   "what is the implementer doing on DEMO-30",
			replies: []goingtest.Reply{progress, reply(noImplementerReport), search30, reply(implementerSaid)},
			askedAt: 2,
			again:   search30Asked,
			tool:    contracts.GoingSearchTool,
			final:   implementerSaid,
		},
		{
			name:    "issues in a status, before any read, are asked to read the progress",
			words:   "which DEMO issues are in testing",
			replies: []goingtest.Reply{reply(inTesting), progress, reply(inTesting)},
			askedAt: 1,
			again:   progressAsked,
			tool:    going.ReadProgress,
			final:   inTesting,
		},
		{
			name:    "a comment's text, after read_progress alone, is asked to search",
			words:   "what did the planner say on DEMO-7",
			replies: []goingtest.Reply{progress, reply(noReport), search, reply(fromSearch)},
			askedAt: 2,
			again:   searchAsked,
			tool:    contracts.GoingSearchTool,
			final:   fromSearch,
		},
		{
			name:    "no session that claims an issue beside the no-answer words, to words that ask for a chart, after read_progress returned rows, is asked in one sentence to read the roster and to answer from those rows",
			words:   "show a chart of the sessions that claim DEMO-9",
			replies: []goingtest.Reply{progress, reply("Dispatch holds no answer, and " + unclaimed + "."), roster, reply(unclaimed)},
			askedAt: 2,
			again:   rosterAsked + " " + rowsAsked,
			tool:    going.ReadRoster,
			final:   unclaimed,
		},
		{
			name:    "no answer in reply to the roster's sentence, to words that ask for a chart, after read_progress returned rows, stands",
			words:   "show a chart of the sessions that claim DEMO-9",
			replies: []goingtest.Reply{progress, reply(unclaimed), roster, reply(noAnswer)},
			askedAt: 2,
			again:   rosterAsked,
			tool:    going.ReadRoster,
			final:   noAnswer,
		},
		{
			name:    "no answer in reply to the progress's sentence, to words that ask for a chart, after read_progress returned rows, stands",
			words:   "show a chart of the DEMO issues in testing",
			replies: []goingtest.Reply{reply(inTesting), progress, reply(noAnswer)},
			askedAt: 1,
			again:   progressAsked,
			tool:    going.ReadProgress,
			final:   noAnswer,
		},
		{
			name:    "no answer in reply to the search's sentence, to words that ask for a table, after read_progress returned rows, stands",
			words:   "show a table of what the planner said on DEMO-7",
			replies: []goingtest.Reply{progress, reply(noReport), search, reply(noAnswer)},
			askedAt: 2,
			again:   searchAsked,
			tool:    contracts.GoingSearchTool,
			final:   noAnswer,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			model := goingtest.NewModel(t, c.replies...)
			answerer := testAnswerer(t, model, going.AnswererConfig{})
			stream := &answerStream{}
			request := testReads().request(c.words, stream)
			request.Reads = map[string]going.ReadFunc{
				going.ReadRoster: func(context.Context, json.RawMessage) (going.Read, error) {
					return going.Read{Tables: map[string][]map[string]any{"sessions": {
						{"session_id": "session-planner-01", "title": "DEMO planner", "state": "live", "claims": []map[string]any{{"issue": "DEMO-7"}}},
					}}}, nil
				},
				// DEMO's issues by status, none of them in testing, and its open issues.
				going.ReadProgress: func(context.Context, json.RawMessage) (going.Read, error) {
					return going.Read{Tables: map[string][]map[string]any{
						"statuses": {{"status": "todo", "count": 2}, {"status": "in_progress", "count": 1}},
						"issues": {
							{"key": "DEMO-30", "title": "The search route", "status": "in_progress"},
							{"key": "DEMO-31", "title": "The search page", "status": "todo"},
						},
					}}, nil
				},
			}
			if err := answerer.Run(t.Context(), request, stream.emit); err != nil {
				t.Fatalf("Run: %v", err)
			}

			stream.ended(t)
			requests := model.Requests()
			if len(requests) != len(c.replies) {
				t.Fatalf("model served %d calls, want %d", len(requests), len(c.replies))
			}
			// The call that asks again ends with the refusal and requires the read it names; no
			// other call ends with a refusal or requires a read.
			askedAgain(t, requests, map[int]string{c.askedAt: c.again})
			for i, request := range requests {
				want := ""
				if i == c.askedAt {
					want = c.tool
				}
				if got := chosenTool(t, request); got != want {
					t.Errorf("call %d's tool choice names %q, want %q", i+1, got, want)
				}
			}
			if got, want := stream.answer(), shownAs(c.final); got != want {
				t.Errorf("the reader was shown %q, want the reply the run accepted alone, %q", got, want)
			}
			outcome := stream.reported(t)
			if outcome.StructuredOutput != going.StructuredOutputAccepted || outcome.Final == nil || outcome.Final.Answer != c.final {
				t.Errorf("outcome = %+v, want the reply %q accepted", outcome, c.final)
			}
		})
	}
}

// TestTheShortAnswerToAQuestionOfLinksIsAskedForTheFullAnswer: no read a run may call returns the
// blocks and blocked_by links between issues, so to words that ask about them - a block word
// beside an issue noun or an issue key, such as "how many blocked issues are in DEMO?", "what
// does DEMO-30 block?" or "is there a block on DEMO-31?", or alone on an issue's page, such as
// "whats blocked by this" on DEMO-30's, and beside no word that names a session or a role - an
// answer stands only where one of its sentences says the question needs the full answer and no
// part of it outside that full-answer phrase names a block or says Dispatch holds no answer.
//
// After read_progress of DEMO, which holds every number the answers write, an answer that says
// DEMO has no blocked issues, in each of its wordings, one that says no DEMO issue waits on
// another, which names no block, and one of no answer are each asked once more, on a call that
// requires no read, to say that the question needs the full answer, and that answer stands; it
// stands at once where it is the first. So is each sentence that says the question needs the full
// answer but names a block before that phrase or after the clause break that ends it - a "though"
// before it, a ", but" or a ";" after it, or the "is" of "The full answer is that DEMO has no
// blocked issues." - and its control stands at once: the same sentence with no block named there,
// or, for the "is", "This needs the full answer, which reads the issues' links.". A phrase that
// goes on past ", which" may name the blocks it reads, and the same words after ", but" are asked.
//
// Each row the words decide has a control beside it, whose words differ in what the rule reads
// and whose outcome is the other one. "DEMO-31 has no block." is asked to "is there a block on
// DEMO-31?", where "block" after an article is a block between issues as any other is, and stands
// to "is there an ask block on DEMO-31?", a block of a document; "DEMO-30 blocks no other issue."
// is asked to "can you check blocks on DEMO-30?", where "check" is a verb, and stands to "what
// does the check block on DEMO-30's spec say?", a block of a document; "DEMO-7 blocks no other
// issue." stands to "what do DEMO-7's check blocks say?" and to "what do DEMO-7’s check blocks
// say?", where a possessive comes before "check", and is asked to "can you check blocks on
// DEMO-7?", where neither a possessive nor a determiner does; the counts are asked to "draw a
// block of DEMO's issues by status" and stand to "draw a table of DEMO's issues by status"; the
// roster's answer stands to "is the implementer blocked?" on DEMO-30's page and to "is the agent
// on DEMO-7 blocked?", which ask about a session, and is asked to "is this blocked?" on that page
// and to "is DEMO-7 blocked?"; and an answer from the search that finds the ask of DEMO-7's spec
// stands to "what does the ask block on DEMO-7's spec ask?" and is asked to "what does DEMO-7
// block?". Other words that ask of no link between issues are not held to it
// either: an answer stands at once to "which agents are blocked on a person?", which the roster
// answers, on an issue's page or on none; to "whats blocked by this" on no issue's page; and to
// "what is DEMO-7 about?", whose search finds DEMO-7's text, which says it is blocked.
func TestTheShortAnswerToAQuestionOfLinksIsAskedForTheFullAnswer(t *testing.T) {
	t.Parallel()
	const (
		blockedIssues = "how many blocked issues are in DEMO?"
		fullAnswer    = "This needs the full answer, which reads the issues' links."
		linksRead     = "This needs the full answer, which reads the issues' blocks and blocked_by links."
		waits         = "DEMO planner waits on one open ask."
		quota         = "DEMO-7 tracks the CSV export, which is blocked on the S3 quota."
		noneBlocked   = "DEMO-30 blocks no other issue."
		sevenBlocks   = "DEMO-7 blocks no other issue."
		noBlock       = "DEMO-31 has no block."
		byStatus      = "DEMO has 3 issues in triage and 5 in todo."
		implementer   = "The implementer waits on one open ask."
		agentOnIssue  = "The implementer on DEMO-7 waits on one open ask."
		askBlock      = "The ask block on DEMO-7's spec asks which bucket the CSV export writes to."
	)
	// The sentence the refusal asks again with.
	linksAsked := going.NoLinkRead
	progress := goingtest.Reply{ToolCalls: []goingtest.ToolCall{{ID: "call_progress", Name: going.ReadProgress, Arguments: `{"project":"DEMO"}`}}}
	roster := goingtest.Reply{ToolCalls: []goingtest.ToolCall{{ID: "call_roster", Name: going.ReadRoster, Arguments: `{}`}}}
	search := goingtest.Reply{ToolCalls: []goingtest.ToolCall{{ID: "call_search", Name: contracts.GoingSearchTool, Arguments: `{"q":"DEMO-7"}`}}}
	reply := func(answer string) goingtest.Reply {
		return goingtest.Reply{Final: &goingtest.Final{Answer: answer}, Chunk: 5}
	}
	// The items every search of the run finds: DEMO-7, whose text says it is blocked, and the ask
	// of the ask block on DEMO-7's spec.
	csvHit := going.Hit{Kind: "issue", ID: "DEMO-7", Title: "The CSV export", Href: "/issues/DEMO-7"}
	askHit := going.Hit{Kind: "ask", ID: "c5a5b0c7", Title: "The export's bucket", Href: "/issues/DEMO-7/spec?ask=c5a5b0c7"}
	type row struct {
		name, words string
		// page is the issue the page names where the words were typed (Request.Page), or empty.
		page    string
		replies []goingtest.Reply
		// asked says the third call asks again, ending with linksAsked; final is the reply the
		// run accepts.
		asked bool
		final string
	}
	var rows []row
	for _, wording := range []string{
		"DEMO has no blocked issues. Status counts are triage 3, todo 5.",
		"DEMO has 0 blocked issues.",
		"Dispatch holds no answer to the question.",
		"DEMO has 8 issues; none of those is blocked.",
		"No DEMO issue waits on another.",
		// A sentence that names a block before the full-answer phrase, or after the clause
		// break that ends it: a "though" before it, a ", but" or a ";" after it, or an "is"
		// that says what the full answer is. The second last is the control of linksRead, which
		// stands below; fullAnswer, which stands below, is the control of the last.
		"DEMO has no blocked issues, though the full answer reads the links.",
		"This needs the full answer, but DEMO-30 blocks no other issue.",
		"This needs the full answer, which reads the links; DEMO-30 blocks nothing.",
		"This needs the full answer, but it reads the issues' blocks and blocked_by links.",
		"The full answer is that DEMO has no blocked issues.",
	} {
		rows = append(rows, row{name: "asked for the full answer: " + wording, words: blockedIssues,
			replies: []goingtest.Reply{progress, reply(wording), reply(fullAnswer)}, asked: true, final: fullAnswer})
	}
	for _, wording := range []string{
		fullAnswer,
		linksRead,
		// linksRead names the blocks inside its full-answer phrase, which goes on past ", which".
		// The last three are the controls of the first three sentences above: each names no
		// block outside its full-answer phrase.
		"DEMO has 8 issues, though the full answer reads the links.",
		"This needs the full answer, which reads whether DEMO-30 blocks another issue.",
		"This needs the full answer, which reads the links, which say what DEMO-30 blocks.",
	} {
		rows = append(rows, row{name: "the full answer stands at once: " + wording, words: blockedIssues,
			replies: []goingtest.Reply{progress, reply(wording)}, final: wording})
	}
	rows = append(rows,
		row{name: "what an issue blocks is asked for the full answer", words: "what does DEMO-30 block?",
			replies: []goingtest.Reply{progress, reply("DEMO has no blocked issues. Status counts are triage 3, todo 5."), reply(fullAnswer)}, asked: true, final: fullAnswer},
		row{name: "what is blocked by the page's issue is asked for the full answer", words: "whats blocked by this", page: "DEMO-30",
			replies: []goingtest.Reply{progress, reply(noneBlocked), reply(fullAnswer)}, asked: true, final: fullAnswer},
		row{name: "the same words on no issue's page ask of no link: " + noneBlocked, words: "whats blocked by this",
			replies: []goingtest.Reply{progress, reply(noneBlocked)}, final: noneBlocked},
		row{name: "a block after an article is asked for the full answer: " + noBlock, words: "is there a block on DEMO-31?",
			replies: []goingtest.Reply{progress, reply(noBlock), reply(fullAnswer)}, asked: true, final: fullAnswer},
		row{name: "an ask block asks of no link: " + noBlock, words: "is there an ask block on DEMO-31?",
			replies: []goingtest.Reply{progress, reply(noBlock)}, final: noBlock},
		row{name: "blocks a verb names is asked for the full answer: " + noneBlocked, words: "can you check blocks on DEMO-30?",
			replies: []goingtest.Reply{progress, reply(noneBlocked), reply(fullAnswer)}, asked: true, final: fullAnswer},
		row{name: "the check block of a document asks of no link: " + noneBlocked, words: "what does the check block on DEMO-30's spec say?",
			replies: []goingtest.Reply{progress, reply(noneBlocked)}, final: noneBlocked},
		row{name: "the check blocks after a possessive ask of no link: " + sevenBlocks, words: "what do DEMO-7's check blocks say?",
			replies: []goingtest.Reply{search, reply(sevenBlocks)}, final: sevenBlocks},
		row{name: "the check blocks after a possessive with a curly apostrophe ask of no link: " + sevenBlocks, words: "what do DEMO-7’s check blocks say?",
			replies: []goingtest.Reply{search, reply(sevenBlocks)}, final: sevenBlocks},
		row{name: "blocks a verb names is asked for the full answer: " + sevenBlocks, words: "can you check blocks on DEMO-7?",
			replies: []goingtest.Reply{search, reply(sevenBlocks), reply(fullAnswer)}, asked: true, final: fullAnswer},
		row{name: "a block of issues to draw is asked for the full answer: " + byStatus, words: "draw a block of DEMO's issues by status",
			replies: []goingtest.Reply{progress, reply(byStatus), reply(fullAnswer)}, asked: true, final: fullAnswer},
		row{name: "a table of issues to draw asks of no link: " + byStatus, words: "draw a table of DEMO's issues by status",
			replies: []goingtest.Reply{progress, reply(byStatus)}, final: byStatus},
		row{name: "agents blocked on a person ask of no link: " + waits, words: "which agents are blocked on a person?",
			replies: []goingtest.Reply{roster, reply(waits)}, final: waits},
		row{name: "agents blocked on a person ask of no link on an issue's page: " + waits, words: "which agents are blocked on a person?", page: "DEMO-30",
			replies: []goingtest.Reply{roster, reply(waits)}, final: waits},
		row{name: "a role blocked on an issue's page asks of no link: " + implementer, words: "is the implementer blocked?", page: "DEMO-30",
			replies: []goingtest.Reply{roster, reply(implementer)}, final: implementer},
		row{name: "the page's issue blocked is asked for the full answer: " + implementer, words: "is this blocked?", page: "DEMO-30",
			replies: []goingtest.Reply{roster, reply(implementer), reply(fullAnswer)}, asked: true, final: fullAnswer},
		row{name: "an agent on an issue blocked asks of no link: " + agentOnIssue, words: "is the agent on DEMO-7 blocked?",
			replies: []goingtest.Reply{roster, reply(agentOnIssue)}, final: agentOnIssue},
		row{name: "an issue blocked is asked for the full answer: " + agentOnIssue, words: "is DEMO-7 blocked?",
			replies: []goingtest.Reply{roster, reply(agentOnIssue), reply(fullAnswer)}, asked: true, final: fullAnswer},
		row{name: "an issue whose text names a block asks of no link: " + quota, words: "what is DEMO-7 about?",
			replies: []goingtest.Reply{search, reply(quota)}, final: quota},
		row{name: "a document's ask block asks of no link: " + askBlock, words: "what does the ask block on DEMO-7's spec ask?",
			replies: []goingtest.Reply{search, reply(askBlock)}, final: askBlock},
		row{name: "what an issue blocks, after a search, is asked for the full answer: " + askBlock, words: "what does DEMO-7 block?",
			replies: []goingtest.Reply{search, reply(askBlock), reply(fullAnswer)}, asked: true, final: fullAnswer})
	for _, c := range rows {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			model := goingtest.NewModel(t, c.replies...)
			answerer := testAnswerer(t, model, going.AnswererConfig{})
			stream := &answerStream{}
			found := &reads{hits: []going.Hit{csvHit, askHit}, bodies: map[string]string{
				csvHit.Key(): "The CSV export is blocked on the S3 quota.",
				askHit.Key(): "Which bucket does the CSV export write to: the shared exports bucket or one of its own?",
			}}
			request := found.request(c.words, stream)
			request.Page = c.page
			request.Reads = map[string]going.ReadFunc{
				// The planner's session, with its one open ask, and the implementer's, which holds
				// DEMO-30 and DEMO-7 and has one open ask.
				going.ReadRoster: func(context.Context, json.RawMessage) (going.Read, error) {
					return going.Read{Tables: map[string][]map[string]any{"sessions": {
						{"session_id": "session-planner-01", "title": "DEMO planner", "state": "live", "open_asks": 1},
						{"session_id": "session-implementer-01", "title": "DEMO implementer", "state": "live", "open_asks": 1,
							"claims": []map[string]any{{"issue": "DEMO-30"}, {"issue": "DEMO-7"}}},
					}}}, nil
				},
				// DEMO's 8 issues, none done, by status, and two of its open issues: every number
				// an answer above writes is one this read holds, so no rule but the links' refuses it.
				going.ReadProgress: func(context.Context, json.RawMessage) (going.Read, error) {
					return going.Read{
						Facts: map[string]any{"project": "DEMO", "issues": 8, "open_issues": 8},
						Tables: map[string][]map[string]any{
							"progress": {{"label": "issues", "done": 0, "total": 8}},
							"statuses": {{"status": "triage", "count": 3}, {"status": "todo", "count": 5}},
							"issues": {
								{"key": "DEMO-30", "title": "The search route", "status": "todo"},
								{"key": "DEMO-31", "title": "The search page", "status": "todo"},
							},
						},
					}, nil
				},
			}
			if err := answerer.Run(t.Context(), request, stream.emit); err != nil {
				t.Fatalf("Run: %v", err)
			}

			stream.ended(t)
			requests := model.Requests()
			if len(requests) != len(c.replies) {
				t.Fatalf("model served %d calls, want %d", len(requests), len(c.replies))
			}
			// The call that asks again ends with the refusal, and no call requires a read: the
			// sentence asks for none.
			var again map[int]string
			if c.asked {
				again = map[int]string{2: linksAsked}
			}
			askedAgain(t, requests, again)
			for i, request := range requests {
				if got := chosenTool(t, request); got != "" {
					t.Errorf("call %d's tool choice names %q, want none", i+1, got)
				}
			}
			if got, want := stream.answer(), shownAs(c.final); got != want {
				t.Errorf("the reader was shown %q, want the reply the run accepted alone, %q", got, want)
			}
			outcome := stream.reported(t)
			if outcome.StructuredOutput != going.StructuredOutputAccepted || outcome.Final == nil || outcome.Final.Answer != c.final {
				t.Errorf("outcome = %+v, want the reply %q accepted", outcome, c.final)
			}
		})
	}
}

// TestTheShortAnswerAskedAgainOnItsLastCallIsAskedForNoRead: where the call that answers a refusal
// is the run's last of contracts.GoingModelCallMax, which agentloop sends with tool_choice none, the
// refusal names no read: an answer that says Dispatch holds no text of a comment, after two reads
// of the roster, is asked with the sentence that names no read rather than asked to search, and an
// answer to a chart question that gives a count no read returned is asked for the answer without
// it rather than asked to read the progress. An answer that says Dispatch holds no blocked
// issues, which no read a run may call covers, is asked there as on any call to say that the
// question needs the full answer, and never that Dispatch holds no answer; so is one that says
// DEMO has none, to words that ask about the blocks between issues. The reply to each sentence is
// the run's last, which the check does not read, and the roster's rows are rows a chart may draw:
// each reply stands, and so does the answer of no answer in reply to the sentence that names no
// read, to words that ask for a chart, since that sentence asks for it; but not the answer of no
// answer in reply to the number rule's sentence that names no read, which asks for the answer
// without the number and invites no answer of no answer, so the server's own rules refuse it and
// the reader is given the server's own sentence in its place.
func TestTheShortAnswerAskedAgainOnItsLastCallIsAskedForNoRead(t *testing.T) {
	t.Parallel()
	const (
		noneWithoutRead   = going.NoneWithoutRead
		countsWithoutRead = going.CountsWithoutRead
		linksAsked        = going.NoLinkRead
		// unchecked is the server's own sentence, which the reader is given in place of a last
		// reply the server's rules refuse.
		unchecked = going.UncheckedAnswer
	)
	roster := goingtest.Reply{ToolCalls: []goingtest.ToolCall{{ID: "call_roster", Name: going.ReadRoster, Arguments: `{}`}}}
	reply := func(answer string) goingtest.Reply {
		return goingtest.Reply{Final: &goingtest.Final{Answer: answer}, Chunk: 5}
	}
	for _, c := range []struct {
		name, words, refused, again, final string
		// ends is the answer the run ends with where it is not final, the reply to the ask.
		ends string
	}{
		{
			name:    "no text of a comment, before a search of the run's own",
			words:   "what is the planner doing on DEMO-7",
			refused: "The planner commented on DEMO-7, but Dispatch does not hold what that comment says.",
			again:   noneWithoutRead,
			final:   "The planner is live on DEMO-7.",
		},
		{
			name:    "no text of a comment, to words that ask for a chart, and no answer in reply",
			words:   "show a chart of what the planner is doing on DEMO-7",
			refused: "The planner commented on DEMO-7, but Dispatch does not hold what that comment says.",
			again:   noneWithoutRead,
			final:   "Dispatch holds no answer to the question.",
		},
		{
			name:    "a count no read returned, to a chart question, before the read that fills the chart",
			words:   "Show a chart of the DEMO project's issues by status.",
			refused: "DEMO has 42 issues.",
			again:   countsWithoutRead,
			final:   "Dispatch holds no answer to the question.",
			ends:    unchecked,
		},
		{
			name:    "no blocked issues, which no read a run may call covers",
			words:   "how many blocked issues are in DEMO?",
			refused: "Dispatch holds no blocked issues in DEMO.",
			again:   linksAsked,
			final:   "This needs the full answer, which reads the issues' links.",
		},
		{
			name:    "no blocked issues, said of DEMO rather than of Dispatch, to words that ask about them",
			words:   "how many blocked issues are in DEMO?",
			refused: "DEMO has no blocked issues. Status counts are triage 3, todo 5.",
			again:   linksAsked,
			final:   "This needs the full answer, which reads the issues' links.",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			replies := []goingtest.Reply{roster, roster, reply(c.refused), reply(c.final)}
			model := goingtest.NewModel(t, replies...)
			answerer := testAnswerer(t, model, going.AnswererConfig{})
			stream := &answerStream{}
			request := testReads().request(c.words, stream)
			request.Reads = map[string]going.ReadFunc{
				going.ReadRoster: func(context.Context, json.RawMessage) (going.Read, error) {
					return going.Read{Tables: map[string][]map[string]any{"sessions": {
						{"session_id": "session-planner-01", "title": "DEMO planner", "state": "live", "last_activity_issue": "DEMO-7"},
					}}}, nil
				},
				going.ReadProgress: func(context.Context, json.RawMessage) (going.Read, error) {
					t.Error("the run read the progress, which no reply calls")
					return going.Read{}, nil
				},
			}
			if err := answerer.Run(t.Context(), request, stream.emit); err != nil {
				t.Fatalf("Run: %v", err)
			}

			stream.ended(t)
			requests := model.Requests()
			if len(requests) != contracts.GoingModelCallMax || len(replies) != contracts.GoingModelCallMax {
				t.Fatalf("model served %d calls, want the run's %d", len(requests), contracts.GoingModelCallMax)
			}
			last := requests[len(requests)-1]
			var sent struct {
				ToolChoice any `json:"tool_choice"`
			}
			if err := json.Unmarshal(last.Body, &sent); err != nil {
				t.Fatalf("the last call's body: %v", err)
			}
			if sent.ToolChoice != "none" {
				t.Errorf("the last call's tool_choice is %v, want none: it is the run's last", sent.ToolChoice)
			}
			if message := last.Messages[len(last.Messages)-1]; message.Role != "user" || message.Content != c.again {
				t.Errorf("the last call ends with the %s message %q, want the user message %q, which names no read", message.Role, message.Content, c.again)
			}
			outcome := stream.reported(t)
			if want := cmp.Or(c.ends, c.final); outcome.StructuredOutput != going.StructuredOutputAccepted || outcome.Final == nil || outcome.Final.Answer != want {
				t.Errorf("outcome = %+v, want the answer %q accepted", outcome, want)
			}
		})
	}
}
