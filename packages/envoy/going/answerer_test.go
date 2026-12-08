package going_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/goingtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// testTokensPerMinute is a quota far past anything one test's prompts cost, so every test but the
// quota's own exercises the pacer without ever waiting on it.
const testTokensPerMinute = 300_000

// testBearer is the bearer the test model's endpoint reads; a static one is the whole credential
// these tests need.
const testBearer = "going-test-bearer"

// testPace is a caller of a test deployment at tokensPerMinute, with a clock of its own.
func testPace(tokensPerMinute int, now func() time.Time) *modelpace.Caller {
	if tokensPerMinute <= 0 {
		return nil
	}
	return modelpace.New(modelpace.Config{Now: now}).Join(modelpace.Share{TokensPerMinute: tokensPerMinute, StatesQuota: true})
}

// The two items a test's seeding search finds, and one target no citation set holds: the filter
// admits a link by its href alone, so the href is what a reply links.
var (
	routeHit = going.Hit{
		Kind:  "issue",
		ID:    "DEMO-12",
		Title: "The answer route",
		Href:  "/issues/DEMO-12",
	}
	planHit = going.Hit{
		Kind:  "artifact",
		ID:    "plan-md",
		Title: "The plan",
		Href:  "/issues/DEMO-12/artifact/plan-md",
	}
)

const outsideAnswerHref = "/issues/DEMO-99"

// errStreamWriter is the failure a test's stream writer hands back, which is the one failure Run
// reports to its caller.
var errStreamWriter = errors.New("the reader's connection is gone")

// answerStream is everything one run emitted, so a test reads the stream as a reader does, and
// the outcome the run reported. It fails at the event failAt names, by its number or by its
// name, which is how a test proves a run hands the writer's failure back.
type answerStream struct {
	events   []going.Event
	failAt   int
	failName string
	outcomes []going.Outcome
}

func (s *answerStream) emit(event going.Event) error {
	number := len(s.events) + 1
	if (s.failAt > 0 && number == s.failAt) || (s.failName != "" && event.Name == s.failName) {
		return errStreamWriter
	}
	s.events = append(s.events, event)
	return nil
}

// outcome records what the run said its answer came to, and the frames it had emitted by then.
func (s *answerStream) outcome(outcome going.Outcome) error {
	s.outcomes = append(s.outcomes, outcome)
	return nil
}

// reported is the one outcome the run reported, and fails the test when it reported none or more.
func (s *answerStream) reported(t *testing.T) going.Outcome {
	t.Helper()
	if len(s.outcomes) != 1 {
		t.Fatalf("the run reported %d outcomes, want exactly 1: %+v", len(s.outcomes), s.outcomes)
	}
	return s.outcomes[0]
}

// names is every event's name in the order it was emitted.
func (s *answerStream) names() []string {
	out := make([]string, len(s.events))
	for i, event := range s.events {
		out[i] = event.Name
	}
	return out
}

// text is the whole answer a reader saw, which a dropped link must hold no byte of.
func (s *answerStream) text() string {
	return textOf(s.events)
}

// textOf is the text of the text frames among events, in order.
func textOf(events []going.Event) string {
	var out strings.Builder
	for _, event := range events {
		if data, ok := event.Data.(going.TextData); ok {
			out.WriteString(data.Text)
		}
	}
	return out.String()
}

// count is how many events of that name the stream holds.
func (s *answerStream) count(name string) int {
	found := 0
	for _, event := range s.events {
		if event.Name == name {
			found++
		}
	}
	return found
}

// answer is the answer the reader is shown: the text of the frames after the stream's last
// replace frame, each of which voids every frame of the answer before it, or of every frame where
// it holds none.
func (s *answerStream) answer() string {
	names := s.names()
	for at := len(names) - 1; at >= 0; at-- {
		if names[at] == contracts.GoingEventReplace {
			return textOf(s.events[at+1:])
		}
	}
	return textOf(s.events)
}

// replaced checks that the stream holds one replace frame, after the text frames of the answer
// the check refused and nothing else, where want is true, and none where it is false.
func (s *answerStream) replaced(t *testing.T, want bool) {
	t.Helper()
	frames := 0
	if want {
		frames = 1
	}
	s.replaces(t, frames)
}

// replaces checks that the stream holds want replace frames, each right after a text frame of the
// answer it voids, with text frames and replace frames alone before the last of them.
func (s *answerStream) replaces(t *testing.T, want int) {
	t.Helper()
	names := s.names()
	if got := s.count(contracts.GoingEventReplace); got != want {
		t.Errorf("stream %v holds %d replace frames, want %d", names, got, want)
		return
	}
	voided := false
	for at := len(names) - 1; at >= 0; at-- {
		switch {
		case names[at] == contracts.GoingEventReplace:
			voided = true
			if at == 0 || names[at-1] != contracts.GoingEventText {
				t.Errorf("stream %v, want a text frame of the refused answer right before each replace frame", names)
			}
		case voided && names[at] != contracts.GoingEventText:
			t.Errorf("stream %v, want the refused answers' text frames before its last replace frame, and nothing else", names)
		}
	}
}

// streamedRefusal reports whether the stream of replies sends a replace frame where call askedAt
// asks again: it does where the refused reply, the one served just before that call, is an answer
// that streamed, as every answer does but one that opens with the no-answer words, which waits
// for its reply to be accepted; it does not where that answer waited, or where no call asks again.
func streamedRefusal(replies []goingtest.Reply, askedAt int) bool {
	if askedAt < 1 {
		return false
	}
	refused := replies[askedAt-1].Final
	return refused != nil && !strings.HasPrefix(strings.TrimSpace(refused.Answer), "Dispatch holds no answer")
}

// first is the first event of that name, and fails the test when the stream holds none.
func (s *answerStream) first(t *testing.T, name string) going.Event {
	t.Helper()
	for _, event := range s.events {
		if event.Name == name {
			return event
		}
	}
	t.Fatalf("stream holds no %s event, only %v", name, s.names())
	return going.Event{}
}

// terminal checks the one rule every run keeps - exactly one terminal event, and last - and
// answers it.
func (s *answerStream) terminal(t *testing.T) going.Event {
	t.Helper()
	terminals := 0
	for _, event := range s.events {
		if event.Terminal() {
			terminals++
		}
	}
	if terminals != 1 {
		t.Fatalf("stream holds %d terminal events, want exactly 1: %v", terminals, s.names())
	}
	last := s.events[len(s.events)-1]
	if !last.Terminal() {
		t.Fatalf("stream ends with %s, want its terminal event last: %v", last.Name, s.names())
	}
	return last
}

// ended checks the stream ended with end, an answer.
func (s *answerStream) ended(t *testing.T) {
	t.Helper()
	if got := s.terminal(t).Name; got != contracts.GoingEventEnd {
		t.Fatalf("stream ended with %s, want %s: %v", got, contracts.GoingEventEnd, s.names())
	}
}

// code is the error frame's own code, and fails the test when the run ended any other way.
func (s *answerStream) code(t *testing.T) string {
	t.Helper()
	event := s.terminal(t)
	data, ok := event.Data.(going.ErrorData)
	if !ok {
		t.Fatalf("stream ended with %s %+v, want an error frame", event.Name, event.Data)
	}
	return data.Code
}

// reads is the two reads a run makes through its caller: it answers every search with the same
// hits and counts the words each search was made with, which is how a test sees the run's own
// seeding search counted as the first.
type reads struct {
	hits    []going.Hit
	bodies  map[string]string
	queries []string
	err     error
	// served is how many searches are answered before err is: zero fails the run's own seeding
	// search, and one fails the first search the model asks for.
	served int
}

// request is one question over these reads, whose outcome stream records.
func (r *reads) request(words string, stream *answerStream) going.Request {
	return going.Request{
		Words: words,
		Search: func(ctx context.Context, q string) ([]going.Hit, error) {
			r.queries = append(r.queries, q)
			// A real store read answers the context's own ending first (pgx does), which is
			// what makes a read taken after the run was stopped context.Canceled rather than
			// the store's own refusal.
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if r.err != nil && len(r.queries) > r.served {
				return nil, r.err
			}
			return r.hits, nil
		},
		Bodies: func(_ context.Context, hits []going.Hit) (map[string]string, error) {
			found := make(map[string]string, len(hits))
			for _, hit := range hits {
				if body, ok := r.bodies[hit.Key()]; ok {
					found[hit.Key()] = body
				}
			}
			return found, nil
		},
		OnOutcome: stream.outcome,
	}
}

// testReads is the question's own hits, each with a short body.
func testReads() *reads {
	return &reads{
		hits: []going.Hit{routeHit, planHit},
		bodies: map[string]string{
			routeHit.Key(): "The route answers one question from what Dispatch holds.",
			planHit.Key():  "The plan counts the server's own search as the first of three.",
		},
	}
}

// testModel is the answering model at model's endpoint, on the protocol a deployment's chat
// model speaks, so every test drives agentloop's own provider, route, sign-in and reading of the
// stream.
func testModel(model *goingtest.Model) agentloop.Model {
	return agentloop.Model{
		Endpoint: agentloop.Endpoint{
			Kind:    agentloop.OpenAIChat,
			BaseURL: model.URL + "/openai/v1",
			Token:   func(context.Context) (string, error) { return testBearer, nil },
		},
		ID: "going-test-deployment",
	}
}

// testAnswerer builds an Answerer over the real model loop against model.
func testAnswerer(t *testing.T, model *goingtest.Model, cfg going.AnswererConfig) *going.Answerer {
	t.Helper()
	if cfg.Model.ID == "" {
		cfg.Model = testModel(model)
	}
	if cfg.Pace == nil {
		cfg.Pace = testPace(testTokensPerMinute/4, nil)
	}
	answerer, err := going.NewAnswerer(cfg)
	if err != nil {
		t.Fatalf("NewAnswerer: %v", err)
	}
	return answerer
}

// answer is a turn that answers with text, as the call asks for it: the Final object with no
// block when it asks for one, the text as prose when it does not.
func answer(text string) goingtest.Reply {
	return goingtest.Reply{Final: &goingtest.Final{Answer: text}}
}

// searchCall is a turn that calls the one tool with q.
func searchCall(id, q string) goingtest.Reply {
	return goingtest.Reply{ToolCalls: []goingtest.ToolCall{{
		ID:        id,
		Name:      contracts.GoingSearchTool,
		Arguments: fmt.Sprintf(`{"q":%q}`, q),
	}}}
}

// answerWords is a reply of n distinct words, so a cut can be located in the answer.
func answerWords(n int) string {
	var out strings.Builder
	for i := range n {
		if i > 0 {
			out.WriteByte(' ')
		}
		fmt.Fprintf(&out, "word%d", i)
	}
	return out.String()
}

// TestNewAnswererRefusesAnAnswererWithoutAModel: an answerer with no model, or one whose endpoint
// reads no credential, is a programming error, refused at boot rather than at the first question.
func TestNewAnswererRefusesAnAnswererWithoutAModel(t *testing.T) {
	model := testModel(goingtest.NewModel(t))
	tokenless := model
	tokenless.Endpoint.Token = nil
	for name, cfg := range map[string]going.AnswererConfig{
		"no model":      {Pace: testPace(testTokensPerMinute/4, nil)},
		"no credential": {Model: tokenless},
	} {
		if _, err := going.NewAnswerer(cfg); err == nil {
			t.Errorf("%s: NewAnswerer returned no error", name)
		}
	}
}

// TestAnswerThroughAgentloop: one real call through agentloop, asked for the Final object, whose
// answer streams as the answer property grows: the reader is given it in several text frames
// while the model writes, each cleared by the filter - the link to a hit the model was given
// reaches the reader as the item frame and its own visible text, and markdown punctuation is
// escaped. The block is handed to the caller and is no frame of the stream.
func TestAnswerThroughAgentloop(t *testing.T) {
	link := fmt.Sprintf("[%s](%s)", routeHit.Title, routeHit.Href)
	spec := `{"series":[{"name":"opened","points":[3,5,2]}]}`
	model := goingtest.NewModel(t, goingtest.Reply{
		Final: &goingtest.Final{
			Answer: "The order is settled on " + link + ", and it is *final* for now.",
			Block:  goingtest.Block{Kind: "chart", Title: "Opened a week", Spec: spec},
		},
		Chunk: 5,
	})
	answerer := testAnswerer(t, model, going.AnswererConfig{})
	stream := &answerStream{}
	search := testReads()

	if err := answerer.Run(t.Context(), search.request("who owns the broadcast order", stream), stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}

	stream.ended(t)
	if got := stream.count(contracts.GoingEventText); got < 2 {
		t.Errorf("the answer reached the reader in %d text frames, want several: it streams as the answer property grows (%v)", got, stream.names())
	}
	text := stream.text()
	if !strings.Contains(text, routeHit.Title) {
		t.Errorf("answer = %q, want it to hold the link's own text %q", text, routeHit.Title)
	}
	if strings.Contains(text, routeHit.Href) || strings.Contains(text, "](") {
		t.Errorf("answer = %q, want no link syntax in a text frame: the item frame is the link", text)
	}
	if !strings.Contains(text, `\*final\*`) {
		t.Errorf("answer = %q, want the emphasis escaped as plain text", text)
	}
	for _, leaked := range []string{`"answer"`, `"block"`, spec, "Opened a week"} {
		if strings.Contains(text, leaked) {
			t.Errorf("answer = %q, want none of the object around the answer, but it holds %q", text, leaked)
		}
	}
	if got := stream.count(contracts.GoingEventItem); got != 1 {
		t.Fatalf("stream holds %d item events, want 1: %v", got, stream.names())
	}
	item, ok := stream.first(t, contracts.GoingEventItem).Data.(going.ItemData)
	if !ok || item.Href != routeHit.Href || item.ID != routeHit.ID {
		t.Errorf("item = %+v, want the hit the answer linked (%s %s)", item, routeHit.ID, routeHit.Href)
	}
	if got := stream.count(contracts.GoingEventChanged) + stream.count(contracts.GoingEventNone); got != 0 {
		t.Errorf("stream holds %d changed or none events, want none: %v", got, stream.names())
	}

	// The one call asked for the Final object, as a json_schema response format, with the
	// question, the items, the search tool and the stated output bound.
	requests := model.Requests()
	if len(requests) != 1 {
		t.Fatalf("model served %d calls, want 1", len(requests))
	}
	var format struct {
		Type       string `json:"type"`
		JSONSchema struct {
			Schema struct {
				Required []string `json:"required"`
			} `json:"schema"`
		} `json:"json_schema"`
	}
	if err := json.Unmarshal(requests[0].ResponseFormat, &format); err != nil || format.Type != "json_schema" ||
		!reflect.DeepEqual(format.JSONSchema.Schema.Required, []string{"answer", "block"}) {
		t.Errorf("response_format = %s (%v), want the Final schema as a json_schema format", requests[0].ResponseFormat, err)
	}
	if requests[0].MaxTokens <= 0 {
		t.Errorf("max_tokens = %d, want the run's stated output bound", requests[0].MaxTokens)
	}
	if requests[0].Authorization != "Bearer "+testBearer {
		t.Errorf("Authorization = %q, want the endpoint's token as a bearer", requests[0].Authorization)
	}
	if len(requests[0].Tools) != 1 || requests[0].Tools[0].Name != contracts.GoingSearchTool {
		t.Errorf("tools = %+v, want the one search tool", requests[0].Tools)
	}
	if len(search.queries) != 1 || search.queries[0] != "who owns the broadcast order" {
		t.Errorf("searches = %q, want the one seeding search with the question's words", search.queries)
	}

	// The caller is handed the reply whole: the block the stream carries no frame of.
	outcome := stream.reported(t)
	if outcome.StructuredOutput != going.StructuredOutputAccepted || outcome.Final == nil {
		t.Fatalf("outcome = %+v, want the structured reply accepted", outcome)
	}
	wantBlock := going.FinalBlock{Kind: "chart", Title: "Opened a week", Spec: spec}
	if outcome.Final.Block != wantBlock {
		t.Errorf("final = %+v, want block %+v", outcome.Final, wantBlock)
	}
	if blocks, known := answerer.Blocks(); !blocks || !known {
		t.Errorf("Blocks = %v, %v, want true once a structured reply was accepted", blocks, known)
	}
}

// TestAnswerThroughAgentloopCutsAtTheWordCap: an answer property far past the cap is cut at
// contracts.GoingAnswerWordMax, cut says so with that count, and end still follows - a cut answer
// is an answer.
func TestAnswerThroughAgentloopCutsAtTheWordCap(t *testing.T) {
	model := goingtest.NewModel(t, goingtest.Reply{Final: &goingtest.Final{Answer: answerWords(300)}, Chunk: 7})
	answerer := testAnswerer(t, model, going.AnswererConfig{})
	stream := &answerStream{}

	if err := answerer.Run(t.Context(), testReads().request("how long may an answer be", stream), stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}

	stream.ended(t)
	cut, ok := stream.first(t, contracts.GoingEventCut).Data.(going.CutData)
	if !ok || cut.Words != contracts.GoingAnswerWordMax {
		t.Errorf("cut = %+v, want the answer cut at %d words", cut, contracts.GoingAnswerWordMax)
	}
	if got := len(strings.Fields(stream.text())); got != contracts.GoingAnswerWordMax {
		t.Errorf("answer carries %d words, want %d", got, contracts.GoingAnswerWordMax)
	}
}

// TestTheShortAnswerNamesEachItemByItsKey: the panel
// shows each link as its text alone and lists each linked item by its title beneath. The model is
// told to name each item by its key as its link's text, an item with no key by what it is and its
// issue, to write no title and no value in parentheses beside it, and to say a status that answers
// the question in the sentence; the word bound and the other rules stay.
func TestTheShortAnswerNamesEachItemByItsKey(t *testing.T) {
	model := goingtest.NewModel(t, goingtest.Reply{Final: &goingtest.Final{Answer: "[DEMO-12](" + routeHit.Href + ") holds it."}})
	answerer := testAnswerer(t, model, going.AnswererConfig{})
	stream := &answerStream{}
	if err := answerer.Run(t.Context(), testReads().request("who owns the broadcast order", stream), stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}
	stream.ended(t)
	requests := model.Requests()
	if len(requests) != 1 || len(requests[0].Messages) == 0 || requests[0].Messages[0].Role != "system" {
		t.Fatalf("the model served %d calls, want one whose first message is the system message", len(requests))
	}
	system := requests[0].Messages[0].Content
	for _, said := range []string{
		"Name each item you link by its key as the link's text: an issue by its key, the id it is given with, such as [DEMO-7](/issues/DEMO-7)",
		"an item with no key - a document, an ask, a comment, a message - by what it is and the issue it is on",
		"so write no item's title in your words, and no status or other value of an item in parentheses beside it",
		`Where a status or another value answers the question, say it in the sentence, such as "DEMO-7 is in progress".`,
		fmt.Sprintf("Answer in at most %d words.", contracts.GoingAnswerWordMax),
		"Link each item you use as a markdown link whose target is that item's own href",
	} {
		if !strings.Contains(system, said) {
			t.Errorf("the system message does not say %q", said)
		}
	}
	// The text frames escape every punctuation byte, the key's dash among them.
	if text := stream.text(); !strings.Contains(text, `DEMO\-12 holds it`) {
		t.Errorf("answer = %q, want the item named by its key as the link's text", text)
	}
}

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
		source   = `read_progress with {"project":"DEMO"}`
		rule     = "When the question asks for counts that a read you made holds, give those counts in your answer, in digits"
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
			again:   "Your answer says Dispatch holds no answer, but the read you made in this run that fills the block you drew, " + source + ", holds the answer: write the answer from what that read holds.",
			answer:  counts,
			reads:   1,
		},
		{
			name:    "no answer beside a chart its read cannot fill",
			replies: []goingtest.Reply{read, reply(noAnswer, unfilled), reply(counts, chart)},
			askedAt: 2,
			again:   "Your answer says Dispatch holds no answer, and the block you drew cannot be filled from the read you made in this run, " + source + `: the read holds no table "by_status". That read holds the tables statuses: draw a block one of them fills and write the answer from what that read holds, or, where it holds no answer, say so and write block kind none.`,
			answer:  counts,
			reads:   1,
		},
		{
			name:    "no answer beside a chart whose read the run has not made",
			replies: []goingtest.Reply{reply(noAnswer, chart), read, reply(counts, chart)},
			askedAt: 1,
			again:   "Your answer says Dispatch holds no answer beside a block filled by " + source + ", a read you have not made in this run: call read_progress with those arguments, then write the answer from what it holds, or, where it holds none, say so and write block kind none.",
			answer:  counts,
			reads:   1,
		},
		{
			name:    "no count beside a chart whose read the run has not made",
			replies: []goingtest.Reply{reply(noCount, chart), read, reply(counts, chart)},
			askedAt: 1,
			again:   "Your answer gives no count, and the block you drew is filled by " + source + ", a read you have not made in this run: call read_progress with those arguments, then write the answer with the counts it holds, or, where it holds none, say so and write block kind none.",
			answer:  counts,
			reads:   1,
		},
		{
			name:    "no count beside a chart whose read holds counts",
			replies: []goingtest.Reply{read, reply(noCount, chart), reply(counts, chart)},
			askedAt: 2,
			again:   "Your answer gives none of the counts the question asks for, and the read you made in this run that fills the block you drew, " + source + ", holds them: write the answer with the counts that read holds.",
			answer:  counts,
			reads:   1,
		},
		{
			name:    "an answer that names the read it made, and none of its counts, beside the chart that read fills",
			replies: []goingtest.Reply{read, reply("Calling read_progress for DEMO.", chart), reply(counts, chart)},
			askedAt: 2,
			again:   "Your answer gives none of the counts the question asks for, and the read you made in this run that fills the block you drew, " + source + ", holds them: write the answer with the counts that read holds.",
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
			again:   "Your answer says Dispatch holds no answer, but the words ask for a chart, which read_progress fills, and you have made no such read in this run: call the read the question needs, then write the answer from what it holds, or, where it holds none, say so.",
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
			if system := requests[0].Messages[0]; system.Role != "system" || !strings.Contains(system.Content, rule) {
				t.Errorf("the first message is the %s message %q, want the system message saying %q", system.Role, system.Content, rule)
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
		// The sentences each refusal asks again with.
		countsToRead      = "Your answer gives a number that no read you made in this run returned: every number of the answer must be a count or a total that a read returned, or a number the person's words give, never one you work out from them. Call read_progress, then write the answer with the counts it holds, or, where it holds none, say so."
		countsWithoutRead = "Your answer gives a number that no read you made in this run returned, and this run can make no read that returns it: every number of the answer must be a count or a total that a read returned, or a number the person's words give, never one you work out from them. Write the answer without that number, and without naming a chart, a graph, a plot or a table."
		chartToRead       = "Your answer names a chart, a graph, a plot or a table, and no block is drawn beside it: call read_progress, then write the answer with the counts it holds, and draw a block that read fills or write the answer without naming one."
		chartWithoutRead  = "Your answer names a chart, a graph, a plot or a table, and no block is drawn beside it: write the answer without naming one, and without a number that no read you made in this run returned."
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
		// asked is the refusal, which names the two reads the request holds, the roster first,
		// as a call offers them.
		asked = "Your answer says Dispatch holds no answer, and you have made no read in this run: call the read the question needs, of read_roster or read_progress, then write the answer from what it holds, or, where it holds none, say so."
	)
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
		asked    = "Your answer says Dispatch holds no answer, but the read you made in this run, read_roster with {}, returned rows that name DEMO-7: write the answer from what those rows hold."
		// unchecked is the server's own sentence, which the reader is given in place of a last
		// reply the server's rules refuse.
		unchecked = "Dispatch could not check this answer against what it read. Open in panel for the full answer."
	)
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
		unchecked = "Dispatch could not check this answer against what it read. Open in panel for the full answer."
		// rule is what the system prompt says of a read that returned what the words ask for.
		rule = "A read that returned the counts or rows the question asks for holds its answer: write the answer from that read"
		// The sentences each refusal asks again with. Every one above besideRead asks the model,
		// where what it names holds none, to say so: it invites the answer of no answer.
		beforeRead    = "Your answer says Dispatch holds no answer, but the words ask for a chart, which read_progress fills, and you have made no such read in this run: call the read the question needs, then write the answer from what it holds, or, where it holds none, say so."
		beforeReadS3  = "Your answer says Dispatch holds no answer, but the words ask for a metric, which read_progress fills, and you have made no such read in this run: call the read the question needs, then write the answer from what it holds, or, where it holds none, say so."
		beforeAnyRead = "Your answer says Dispatch holds no answer, and you have made no read in this run: call the read the question needs, of read_progress, then write the answer from what it holds, or, where it holds none, say so."
		countsToRead  = "Your answer gives a number that no read you made in this run returned: every number of the answer must be a count or a total that a read returned, or a number the person's words give, never one you work out from them. Call read_progress, then write the answer with the counts it holds, or, where it holds none, say so."
		besideRows    = `Your answer says Dispatch holds no answer, but the read you made in this run, read_progress with {"project":"DEMO"}, returned rows that may hold it: write the answer from what those rows hold, or, where they hold none, say so.`
		besideUnread  = `Your answer says Dispatch holds no answer beside a block filled by read_progress with {"project":"DEMO"}, a read you have not made in this run: call read_progress with those arguments, then write the answer from what it holds, or, where it holds none, say so and write block kind none.`
		noCountUnread = `Your answer gives no count, and the block you drew is filled by read_progress with {"project":"DEMO"}, a read you have not made in this run: call read_progress with those arguments, then write the answer with the counts it holds, or, where it holds none, say so and write block kind none.`
		unfilledAsked = `Your answer says Dispatch holds no answer, and the block you drew cannot be filled from the read you made in this run, read_progress with {"project":"DEMO"}: the read holds no table "by_status". That read holds the tables statuses: draw a block one of them fills and write the answer from what that read holds, or, where it holds no answer, say so and write block kind none.`
		// The sentences that invite no answer of no answer: they ask for the answer from the read
		// the run made, or with its counts.
		besideRead  = `Your answer says Dispatch holds no answer, but the read you made in this run that fills the block you drew, read_progress with {"project":"DEMO"}, holds the answer: write the answer from what that read holds.`
		noCountRead = `Your answer gives none of the counts the question asks for, and the read you made in this run that fills the block you drew, read_progress with {"project":"DEMO"}, holds them: write the answer with the counts that read holds.`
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
			if system := requests[0].Messages[0]; system.Role != "system" || !strings.Contains(system.Content, rule) {
				t.Errorf("the first message is the %s message %q, want the system message saying %q", system.Role, system.Content, rule)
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

// TestTheShortAnswerKeepsALinkToAnIssueAReadNames: a read whose rows name an issue by its key,
// such as a claim the roster names, gives the run that issue as an item the answer may link,
// though the read gives no item for it, so the answer's link to it reaches the reader as an item
// frame and nothing of it is dropped. A link to an issue no read and no search named is dropped,
// and the stream says so.
func TestTheShortAnswerKeepsALinkToAnIssueAReadNames(t *testing.T) {
	t.Parallel()
	const answer = "The planner holds the claim on [DEMO-7](/issues/DEMO-7) and is live."
	roster := func(claim string) going.ReadFunc {
		return func(context.Context, json.RawMessage) (going.Read, error) {
			return going.Read{Tables: map[string][]map[string]any{"sessions": {
				{"session_id": "session-planner-01", "title": "DEMO planner", "state": "live", "claims": []map[string]any{{"issue": claim}}},
			}}}, nil
		}
	}
	for _, c := range []struct {
		name, claim string
		kept        bool
	}{
		{name: "an issue the roster's claims name is linked", claim: "DEMO-7", kept: true},
		{name: "an issue no read names is dropped", claim: "DEMO-8"},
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
			request.Reads = map[string]going.ReadFunc{going.ReadRoster: roster(c.claim)}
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
		asked      = "Your answer says Dispatch holds no text of what it names, and you have not searched Dispatch for it in this run: call search_dispatch with DEMO-7, then write the answer from the text that search finds, in its own words, or, where it finds none, say so."
	)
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
		// The sentences each refusal asks again with.
		linksAsked    = "Your answer says what the blocks and blocked_by links between issues decide, or that Dispatch holds no answer to a question about them, and no read you made in this run returned those links: a read of the issues with their links returns them, and this run can make no such read. Dispatch holds those links and the full answer reads them, so write instead that this question needs the full answer, such as \"This needs the full answer, which reads the issues' links.\""
		rosterAsked   = "Your answer says Dispatch holds no session or claim of what it names, and you have not read the roster in this run, which holds every session and its claims: call read_roster, then write the answer from what it holds, or, where it holds none, say so."
		progressAsked = "Your answer says Dispatch holds no issue of what it names, and you have not read the progress in this run, which holds the issues and their counts by status: call read_progress, then write the answer from what it holds, or, where it holds none, say so."
		searchAsked   = "Your answer says Dispatch holds no text of what it names, and you have not searched Dispatch for it in this run: call search_dispatch with DEMO-7, then write the answer from the text that search finds, in its own words, or, where it finds none, say so."
		search30Asked = "Your answer says Dispatch holds no text of what it names, and you have not searched Dispatch for it in this run: call search_dispatch with DEMO-30, then write the answer from the text that search finds, in its own words, or, where it finds none, say so."
		rowsAsked     = `Your answer says Dispatch holds no answer, but the read you made in this run, read_progress with {"project":"DEMO"}, returned rows that may hold it: write the answer from what those rows hold, or, where they hold none, say so.`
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
		// The sentence the refusal asks again with.
		linksAsked = "Your answer says what the blocks and blocked_by links between issues decide, or that Dispatch holds no answer to a question about them, and no read you made in this run returned those links: a read of the issues with their links returns them, and this run can make no such read. Dispatch holds those links and the full answer reads them, so write instead that this question needs the full answer, such as \"This needs the full answer, which reads the issues' links.\""
	)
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
		noneWithoutRead   = "Your answer says Dispatch holds none of what it names, but no read or search you made in this run returned that, and this run can make none now: write the answer without saying that Dispatch holds none of it, or say that Dispatch holds no answer to the question."
		countsWithoutRead = "Your answer gives a number that no read you made in this run returned, and this run can make no read that returns it: every number of the answer must be a count or a total that a read returned, or a number the person's words give, never one you work out from them. Write the answer without that number, and without naming a chart, a graph, a plot or a table."
		linksAsked        = "Your answer says what the blocks and blocked_by links between issues decide, or that Dispatch holds no answer to a question about them, and no read you made in this run returned those links: a read of the issues with their links returns them, and this run can make no such read. Dispatch holds those links and the full answer reads them, so write instead that this question needs the full answer, such as \"This needs the full answer, which reads the issues' links.\""
		// unchecked is the server's own sentence, which the reader is given in place of a last
		// reply the server's rules refuse.
		unchecked = "Dispatch could not check this answer against what it read. Open in panel for the full answer."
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

// TestAnswerThroughAgentloopDropsALinkOutsideTheCitationSet: a link to something the model was
// never given reaches a reader as its own text and no more - no target, no link syntax, no item
// - and the stream says the answer was changed.
func TestAnswerThroughAgentloopDropsALinkOutsideTheCitationSet(t *testing.T) {
	model := goingtest.NewModel(t, goingtest.Reply{
		Final: &goingtest.Final{Answer: "The order is settled on [another issue](" + outsideAnswerHref + ") instead."},
		Chunk: 6,
	})
	answerer := testAnswerer(t, model, going.AnswererConfig{})
	stream := &answerStream{}

	if err := answerer.Run(t.Context(), testReads().request("who owns the broadcast order", stream), stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}

	stream.ended(t)
	changed, ok := stream.first(t, contracts.GoingEventChanged).Data.(going.ChangedData)
	if !ok || changed.Dropped != 1 {
		t.Errorf("changed = %+v, want one dropped link", changed)
	}
	if got := stream.text(); strings.Contains(got, outsideAnswerHref) || strings.Contains(got, "](") {
		t.Errorf("answer = %q, want no target and no link syntax of the link the server dropped", got)
	}
	if got := stream.count(contracts.GoingEventItem); got != 0 {
		t.Errorf("stream holds %d item events, want none for an answer that cited nothing", got)
	}
}

// TestRunSaysNoneWhenTheModelWroteNothing: none is the model producing no answer text at all,
// and nothing else. A run whose model answered with no text says none, then ends; a run whose
// answer linked nothing is still an answer, and its end's items of 0 is what says it rests on
// no source.
func TestRunSaysNoneWhenTheModelWroteNothing(t *testing.T) {
	for _, tc := range []struct {
		name string
		text string
		none bool
	}{
		{"the model wrote nothing", "", true},
		{"the answer links nothing", "Dispatch holds no answer to that question.", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := goingtest.NewModel(t, answer(tc.text))
			answerer := testAnswerer(t, model, going.AnswererConfig{})
			stream := &answerStream{}

			if err := answerer.Run(t.Context(), testReads().request("what did nobody write down", stream), stream.emit); err != nil {
				t.Fatalf("Run: %v", err)
			}

			end, ok := stream.terminal(t).Data.(going.EndData)
			if !ok || end.Items != 0 {
				t.Errorf("end = %+v, want an end citing nothing", end)
			}
			want := 0
			if tc.none {
				want = 1
			}
			if got := stream.count(contracts.GoingEventNone); got != want {
				t.Errorf("stream holds %d none events, want %d: %v", got, want, stream.names())
			}
			if tc.none && stream.names()[len(stream.names())-2] != contracts.GoingEventNone {
				t.Errorf("stream ends %v, want %s before its end", stream.names(), contracts.GoingEventNone)
			}
		})
	}
}

// TestStructuredOutputRefusedByA400FallsBackToProse: a service that refuses the structured
// request with a 400 is asked the same again for prose, which streams through the filter as the
// structured answer does; the run has no block and reports the refusal, and the process now knows
// its model draws no block.
func TestStructuredOutputRefusedByA400FallsBackToProse(t *testing.T) {
	link := fmt.Sprintf("[%s](%s)", routeHit.Title, routeHit.Href)
	model := goingtest.NewModel(t, goingtest.Reply{
		Final: &goingtest.Final{
			Answer: "It is settled on " + link + " and on [another](" + outsideAnswerHref + "), *for now*.",
			Block:  goingtest.Block{Kind: "chart", Title: "never drawn", Spec: "{}"},
		},
		RefuseFormat: true,
		Chunk:        5,
	})
	answerer := testAnswerer(t, model, going.AnswererConfig{})
	stream := &answerStream{}

	if err := answerer.Run(t.Context(), testReads().request("who owns the broadcast order", stream), stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}

	stream.ended(t)
	requests := model.Requests()
	if len(requests) != 2 || !requests[0].Structured() || requests[1].Structured() {
		t.Fatalf("model served %d calls, want the refused structured one then one asking for prose", len(requests))
	}
	assertProseAnswer(t, stream)
	if blocks, known := answerer.Blocks(); blocks || !known {
		t.Errorf("Blocks = %v, %v, want false once the service refused a structured request", blocks, known)
	}
}

// TestStructuredOutputRefusedForAnotherCauseFallsBackForThatRunAlone: a 400 whose error names no
// structured output - a content filter's, a context too long - is that run's alone: the run
// answers in prose, and the next run asks for the Final object again and gets blocks.
func TestStructuredOutputRefusedForAnotherCauseFallsBackForThatRunAlone(t *testing.T) {
	model := goingtest.NewModel(t,
		goingtest.Reply{Status: http.StatusBadRequest,
			Message: "The response was filtered due to the prompt triggering the content management policy."},
		goingtest.Reply{Final: &goingtest.Final{Answer: "Dispatch holds no answer to that question."}},
		goingtest.Reply{Final: &goingtest.Final{Answer: "Dispatch holds no answer to that question."}},
	)
	answerer := testAnswerer(t, model, going.AnswererConfig{})
	for run := range 2 {
		stream := &answerStream{}
		if err := answerer.Run(t.Context(), testReads().request("who owns the broadcast order", stream), stream.emit); err != nil {
			t.Fatalf("Run %d: %v", run, err)
		}
		stream.ended(t)
		if run == 0 {
			if _, known := answerer.Blocks(); known {
				t.Error("Blocks is known after a content filter's 400, want unknown: the service never refused the structured output")
			}
		}
	}
	requests := model.Requests()
	if len(requests) != 3 || !requests[0].Structured() || requests[1].Structured() || !requests[2].Structured() {
		t.Fatalf("model served %d calls, want the refused structured one, its prose fallback, then the next run's structured one", len(requests))
	}
	if blocks, known := answerer.Blocks(); !blocks || !known {
		t.Errorf("Blocks = %v, %v after the next run's structured reply was accepted, want true", blocks, known)
	}
}

// TestRunTellsTheStructuredCallTheBlockItMayDraw: the structured call is told the chart the words
// name, which is what lets it write the chart's block; the prose call that follows a refusal is
// not told it, since prose carries no block. The chart is offered because the run holds a read
// that fills one (TestNoBlockIsOfferedWithoutAReadThatFillsIt is the other side).
func TestRunTellsTheStructuredCallTheBlockItMayDraw(t *testing.T) {
	model := goingtest.NewModel(t, goingtest.Reply{
		Final:        &goingtest.Final{Answer: "Claimed."},
		RefuseFormat: true,
	})
	answerer := testAnswerer(t, model, going.AnswererConfig{})
	stream := &answerStream{}
	request := testReads().request("claim DEMO-12 and chart its activity", stream)
	request.Reads = map[string]going.ReadFunc{going.ReadProjectActivity: func(context.Context, json.RawMessage) (going.Read, error) {
		return going.Read{}, nil
	}}
	if err := answerer.Run(t.Context(), request, stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}
	stream.ended(t)
	requests := model.Requests()
	if len(requests) != 2 {
		t.Fatalf("model served %d calls, want the structured one then the prose one", len(requests))
	}
	told := func(request goingtest.ReceivedRequest) string {
		for _, message := range request.Messages {
			if message.Role == "user" {
				return message.Content
			}
		}
		return ""
	}
	structured, prose := told(requests[0]), told(requests[1])
	const chart = "kind: chart"
	if !strings.Contains(structured, chart) {
		t.Errorf("the structured call was told %q, want %q in it", structured, chart)
	}
	if strings.Contains(prose, chart) {
		t.Errorf("the prose call was told %q, want no %q: prose carries no block", prose, chart)
	}
	if !strings.Contains(prose, "claim DEMO-12") {
		t.Errorf("the prose call was told %q, want the question", prose)
	}
}

// TestStructuredOutputRefusedByAMalformedReplyFallsBackForThatRunAlone: a service that ignores
// the response format answers 200 with a reply that does not fit the schema, and the run asks
// again for prose; one such reply says less about the service than a 400, so the next run asks
// for the Final object again.
func TestStructuredOutputRefusedByAMalformedReplyFallsBackForThatRunAlone(t *testing.T) {
	link := fmt.Sprintf("[%s](%s)", routeHit.Title, routeHit.Href)
	model := goingtest.NewModel(t, goingtest.Reply{
		Text:  "It is settled on " + link + " and on [another](" + outsideAnswerHref + "), *for now*.",
		Chunk: 5,
	})
	answerer := testAnswerer(t, model, going.AnswererConfig{})

	for run := range 2 {
		stream := &answerStream{}
		if err := answerer.Run(t.Context(), testReads().request("who owns the broadcast order", stream), stream.emit); err != nil {
			t.Fatalf("Run %d: %v", run, err)
		}
		stream.ended(t)
		assertProseAnswer(t, stream)
	}
	requests := model.Requests()
	if len(requests) != 4 {
		t.Fatalf("model served %d calls over two runs, want two each: a malformed reply sets no flag", len(requests))
	}
	for i, request := range requests {
		if want := i%2 == 0; request.Structured() != want {
			t.Errorf("call %d asked for a structured reply: %v, want %v", i, request.Structured(), want)
		}
	}
	if _, known := answerer.Blocks(); known {
		t.Error("Blocks is known after two malformed replies, want unknown: neither a 400 nor an accepted reply was seen")
	}
}

// TestTheShortAnswerAskedAgainThenRefusedIsGivenTheServersSentence: the check refuses a reply
// that writes a number no read returned, which had streamed, and the run asks the model again
// once. The service answers that ask with a 400, or with a reply that does not fit the schema,
// whose words had streamed or had not. No check reads the reply to the ask, and a prose attempt
// runs with no check, so the run asks for no prose: the reader is shown the server's own sentence
// beside no block, after a replace frame for each refused reply whose words had streamed, and the
// run ends as answered after the call that answered the ask. The prose the model would have
// written, the same number again, is never asked for. A 400 on the ask again whose detail names
// the structured output is remembered as one on a run that has not asked again is: the next run
// of the same answerer asks for prose alone. A 400 or a reply that does not fit on a run that has
// not asked again still falls back to prose
// (TestStructuredOutputRefusedByA400FallsBackToProse and the rows after it).
func TestTheShortAnswerAskedAgainThenRefusedIsGivenTheServersSentence(t *testing.T) {
	t.Parallel()
	const (
		chart = "Show a chart of the DEMO project's issues by status."
		// unreturned writes a count the progress read does not return.
		unreturned = "DEMO has 42 issues."
		// unchecked is the server's own sentence, which the reader is given in place of a reply
		// no check read.
		unchecked = "Dispatch could not check this answer against what it read. Open in panel for the full answer."
		// countsToRead is the sentence the run asks again with, for the number no read returned.
		countsToRead = "Your answer gives a number that no read you made in this run returned: every number of the answer must be a count or a total that a read returned, or a number the person's words give, never one you work out from them. Call read_progress, then write the answer with the counts it holds, or, where it holds none, say so."
	)
	read := goingtest.Reply{ToolCalls: []goingtest.ToolCall{{ID: "call_read", Name: going.ReadProgress, Arguments: `{"project":"DEMO"}`}}}
	refused := goingtest.Reply{Final: &goingtest.Final{Answer: unreturned}, Chunk: 5}
	for _, c := range []struct {
		name string
		// again is the service's answer to the run's ask again.
		again goingtest.Reply
		// replaces is how many refused replies' words had streamed, each of which the run voids.
		replaces int
		// remembered says the 400 names the structured output, so the next run of the same
		// answerer asks for prose alone.
		remembered bool
	}{
		{
			name: "a refusal, then a 400, is given the server's sentence",
			again: goingtest.Reply{Status: http.StatusBadRequest,
				Message: "The response was filtered due to the prompt triggering the content management policy."},
			replaces: 1,
		},
		{
			name: "a refusal, then a 400 that names the structured output, is given the server's sentence, and the next run asks for prose",
			again: goingtest.Reply{Status: http.StatusBadRequest,
				Message: "response_format is not supported by this model"},
			replaces:   1,
			remembered: true,
		},
		{
			name:     "a refusal, then a reply that does not fit and did not stream, is given the server's sentence",
			again:    goingtest.Reply{Text: unreturned, Chunk: 5},
			replaces: 1,
		},
		{
			name:     "a refusal, then a reply that does not fit after its words streamed, is replaced and is given the server's sentence",
			again:    goingtest.Reply{Text: `{"answer":"` + unreturned + `","block":`, Chunk: 5},
			replaces: 2,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			// The last reply is the prose a prose attempt would be given: the number again.
			model := goingtest.NewModel(t, read, refused, c.again, goingtest.Reply{Final: &goingtest.Final{Answer: unreturned}})
			answerer := testAnswerer(t, model, going.AnswererConfig{})
			stream := &answerStream{}
			request := testReads().request(chart, stream)
			request.Reads = map[string]going.ReadFunc{going.ReadProgress: func(context.Context, json.RawMessage) (going.Read, error) {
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
			if len(requests) != 3 {
				t.Fatalf("model served %d calls, want 3: the read, the refused reply and the ask again, and no prose call", len(requests))
			}
			for i, request := range requests {
				if !request.Structured() {
					t.Errorf("call %d asked for prose, want every call structured", i+1)
				}
			}
			askedAgain(t, requests, map[int]string{2: countsToRead})
			stream.replaces(t, c.replaces)
			if got, want := stream.answer(), shownAs(unchecked); got != want {
				t.Errorf("the reader was shown %q as the answer, want the server's sentence alone, %q", got, want)
			}
			outcome := stream.reported(t)
			if outcome.StructuredOutput != going.StructuredOutputAccepted || outcome.Final == nil || outcome.Final.Answer != unchecked {
				t.Fatalf("outcome = %+v, want the server's sentence %q", outcome, unchecked)
			}
			if none := (going.FinalBlock{Kind: going.BlockNone}); outcome.Final.Block != none {
				t.Errorf("the outcome's block is %+v, want none beside the server's sentence", outcome.Final.Block)
			}
			if !c.remembered {
				return
			}
			next := &answerStream{}
			if err := answerer.Run(t.Context(), testReads().request("and how many of them are done", next), next.emit); err != nil {
				t.Fatalf("the next Run: %v", err)
			}
			next.ended(t)
			if requests := model.Requests(); len(requests) < 4 || requests[3].Structured() {
				t.Errorf("the next run made %d calls, its first structured: %v; want it to ask for prose, since the 400 named the structured output",
					len(requests)-3, len(requests) > 3 && requests[3].Structured())
			}
		})
	}
}

// assertProseAnswer checks a run that fell back to prose: its text was cleared by the filter as
// a structured answer's is - the given link kept as its item, the other dropped, punctuation
// escaped - and its outcome is the refusal, with no reply for the caller to draw a block from.
func assertProseAnswer(t *testing.T, stream *answerStream) {
	t.Helper()
	text := stream.text()
	if !strings.Contains(text, routeHit.Title) || !strings.Contains(text, `\*for now\*`) {
		t.Errorf("answer = %q, want the prose cleared and escaped", text)
	}
	if strings.Contains(text, outsideAnswerHref) || strings.Contains(text, "](") {
		t.Errorf("answer = %q, want no link syntax and no target", text)
	}
	if got := stream.count(contracts.GoingEventItem); got != 1 {
		t.Errorf("stream holds %d item events, want the one the prose linked", got)
	}
	if got := stream.count(contracts.GoingEventChanged); got != 1 {
		t.Errorf("stream holds %d changed events, want the dropped link said", got)
	}
	outcome := stream.reported(t)
	if outcome.StructuredOutput != going.StructuredOutputRefused || outcome.Final != nil {
		t.Errorf("outcome = %+v, want the refusal and no structured reply", outcome)
	}
}

// TestStructuredOutputRefusedOnceMakesTheNextRunOneCall: once the service refused a structured
// request with a 400, a later run of the same process asks for prose alone, so a deployment
// whose model serves no structured output pays one call an answer and not two (c20).
func TestStructuredOutputRefusedOnceMakesTheNextRunOneCall(t *testing.T) {
	model := goingtest.NewModel(t, goingtest.Reply{
		Final:        &goingtest.Final{Answer: "Dispatch holds no answer to that question."},
		RefuseFormat: true,
	})
	answerer := testAnswerer(t, model, going.AnswererConfig{})
	first := &answerStream{}
	if err := answerer.Run(t.Context(), testReads().request("who owns the broadcast order", first), first.emit); err != nil {
		t.Fatalf("first Run: %v", err)
	}
	first.ended(t)
	if got := model.Calls(); got != 2 {
		t.Fatalf("the first run made %d calls, want the refused structured one and the prose one", got)
	}

	second := &answerStream{}
	if err := answerer.Run(t.Context(), testReads().request("and who answers it", second), second.emit); err != nil {
		t.Fatalf("second Run: %v", err)
	}
	second.ended(t)
	requests := model.Requests()
	if len(requests) != 3 {
		t.Fatalf("the second run made %d calls, want 1: the refusal was remembered", len(requests)-2)
	}
	if requests[2].Structured() {
		t.Error("the second run asked for a structured reply, want prose alone after a 400")
	}
	if outcome := second.reported(t); outcome.StructuredOutput != going.StructuredOutputRefused || outcome.Final != nil {
		t.Errorf("the second run's outcome = %+v, want the refusal", outcome)
	}
	if !strings.Contains(second.text(), "Dispatch holds no answer") {
		t.Errorf("the second run's answer = %q, want the prose", second.text())
	}
}

// TestRunCountsTheSeedingSearchAsTheFirst: the server's own search is the first of
// contracts.GoingSearchMax, so a model that calls the tool twice is served twice and its third
// call comes back as a refusal it can act on, with the run still ending in an answer.
func TestRunCountsTheSeedingSearchAsTheFirst(t *testing.T) {
	model := goingtest.NewModel(t,
		searchCall("call_1", "the broadcast order"),
		searchCall("call_2", "who owns it"),
		searchCall("call_3", "once more"),
		answer(fmt.Sprintf("It is on [%s](%s).", routeHit.Title, routeHit.Href)),
	)
	answerer := testAnswerer(t, model, going.AnswererConfig{})
	stream := &answerStream{}
	search := testReads()

	if err := answerer.Run(t.Context(), search.request("who owns the broadcast order", stream), stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}

	stream.ended(t)
	want := []string{"who owns the broadcast order", "the broadcast order", "who owns it"}
	if len(search.queries) != contracts.GoingSearchMax || !reflect.DeepEqual(search.queries, want) {
		t.Errorf("searches = %q, want the %d of %v", search.queries, contracts.GoingSearchMax, want)
	}
	if got := model.Calls(); got != contracts.GoingModelCallMax {
		t.Fatalf("model served %d calls, want the three tool turns and the answer", got)
	}
	refusal := toolResult(t, model.Requests()[3].Messages, "call_3")
	if !strings.Contains(refusal, "No search is left") {
		t.Errorf("the third tool call was answered %q, want a refusal the model can act on", refusal)
	}
	if got := stream.count(contracts.GoingEventItem); got != 1 {
		t.Errorf("stream holds %d item events, want the one the answer linked", got)
	}
	if outcome := stream.reported(t); outcome.StructuredOutput != going.StructuredOutputAccepted {
		t.Errorf("outcome = %+v, want the structured reply accepted after the tool turns", outcome)
	}
}

// toolResult is the result one tool call was answered with, as the model received it on the turn
// after it.
func toolResult(t *testing.T, messages []goingtest.Message, callID string) string {
	t.Helper()
	for _, message := range messages {
		if message.ToolCallID == callID {
			return message.Content
		}
	}
	t.Fatalf("the turn carried no result for tool call %s", callID)
	return ""
}

// TestRunTellsTheModelACallFailedInTheResultsOwnText: a refused tool call - one that names no
// words to search for - reaches the model as a result it can act on, and the model answers from
// what it has, so such a result ends no run.
func TestRunTellsTheModelACallFailedInTheResultsOwnText(t *testing.T) {
	model := goingtest.NewModel(t,
		goingtest.Reply{ToolCalls: []goingtest.ToolCall{{
			ID:        "call_1",
			Name:      contracts.GoingSearchTool,
			Arguments: `{"q":"   "}`,
		}}},
		answer(fmt.Sprintf("It is on [%s](%s).", routeHit.Title, routeHit.Href)),
	)
	answerer := testAnswerer(t, model, going.AnswererConfig{})
	stream := &answerStream{}
	search := testReads()

	if err := answerer.Run(t.Context(), search.request("who owns the broadcast order", stream), stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}

	stream.ended(t)
	if got := model.Calls(); got != 2 {
		t.Fatalf("model served %d calls, want the refused tool turn and the answer", got)
	}
	refusal := toolResult(t, model.Requests()[1].Messages, "call_1")
	if !strings.Contains(refusal, "Call it again with q") {
		t.Errorf("the failed call was answered %q, want the words the model can act on", refusal)
	}
	if len(search.queries) != 1 {
		t.Errorf("searches = %q, want the seeding search alone: the call named no words", search.queries)
	}
}

// TestRunEndsWithTheDeadlineWhenTheModelNeverAnswers: a model that holds its response open past
// the caller's deadline ends the run with ANSWER_DID_NOT_ARRIVE, the code of a window that ends
// while the model call waits on its reply, and the run takes the time its caller gave it: the
// model's call is sent under the caller's own deadline, with no shorter bound of the run's or of
// the client's put on it, and the run is still waiting once the model holds the call. The
// caller's deadline lies inside the run's own window
// (contracts.GoingRunWindow), which the run puts on the context (Answerer.Run), so a run that
// keeps it sends the call with exactly that deadline.
// The test ends the deadline itself once the model holds the call (endableDeadline), so no clock
// decides the verdict.
func TestRunEndsWithTheDeadlineWhenTheModelNeverAnswers(t *testing.T) {
	model := goingtest.NewModel(t, goingtest.Reply{Silent: true})
	// The shared model loop sends its calls over http.DefaultTransport (agentloop's
	// newModelTransport), so the test records them there for its own length: it does not call
	// t.Parallel, so Go runs no other test of the package beside it.
	transport := &deadlineTransport{base: http.DefaultTransport}
	http.DefaultTransport = transport
	t.Cleanup(func() { http.DefaultTransport = transport.base })
	answerer := testAnswerer(t, model, going.AnswererConfig{})
	stream := &answerStream{}
	ctx := newEndableDeadline(t, time.Now().Add(20*time.Second))
	callerDeadline, _ := ctx.Deadline()

	ran := make(chan error, 1)
	go func() {
		ran <- answerer.Run(ctx, testReads().request("who owns the broadcast order", stream), stream.emit)
	}()
	// The model counts the call as it arrives and then holds its response, so the run is waiting
	// on it here, and the transport has recorded the call's deadline before sending it.
	testwait.Eventually(t, "the model to take the run's call", func() bool { return model.Calls() == 1 })
	select {
	case err := <-ran:
		t.Fatalf("Run returned %v while the model still held its response, before its caller ended the context", err)
	default:
	}
	if deadlines, unbounded := transport.sent(); unbounded != 0 || len(deadlines) != 1 || !deadlines[0].Equal(callerDeadline) {
		t.Fatalf("the model's call went out under deadlines %v (and %d with none), want one under its caller's own deadline %v: the run put a shorter bound of its own on the time its caller gave it",
			deadlines, unbounded, callerDeadline)
	}

	ctx.end()
	var err error
	testwait.Eventually(t, "the run to end once its caller's context has", func() bool {
		select {
		case err = <-ran:
			return true
		default:
			return false
		}
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := stream.code(t); got != contracts.GoingErrorAnswerDidNotArrive {
		t.Errorf("error code = %s, want %s", got, contracts.GoingErrorAnswerDidNotArrive)
	}
	if got := model.Calls(); got != 1 {
		t.Errorf("model served %d calls, want the one the deadline ended: no fallback follows a deadline", got)
	}
}

// TestARunsWindowEndsItWithTheCodeOfWhatItWaitedOn: what a run waits on as its window ends names
// the code it ends with. A model call waiting on its reply ends it ANSWER_DID_NOT_ARRIVE
// (TestRunEndsWithTheDeadlineWhenTheModelNeverAnswers); every other wait ends it SERVER_BUSY: the
// pacer, which cannot fit the call into the time left; a read the model asked for, which holds
// past the window; the time before the run's second model call; the time before the prose
// attempt's call, after the service refused the structured attempt's call, which waited on its
// reply; and a window that passed before any model call. A 429 the model service answered that
// agentloop did not or could not wait out - its Retry-After lies past the window, or it answered
// the one retry - ends the run SERVER_BUSY too, as the pacer's refusal does. Each row but the last
// has a control that has the time its row lacks, where the run answers; the two 429 rows share
// one. A row whose ending waits on something ends the window itself once the run waits there
// (endableDeadline), so no clock decides the verdict.
func TestARunsWindowEndsItWithTheCodeOfWhatItWaitedOn(t *testing.T) {
	const (
		words      = "who owns the broadcast order"
		chartWords = "Show a chart of the DEMO project's issues by status."
		noCount    = "DEMO issues by status come from the progress counts."
		counts     = "DEMO has 3 issues in progress and 2 done."
	)
	chart := goingtest.Block{Kind: going.BlockChart, Title: "DEMO by status",
		Spec: `{"source":"read_progress","params":{"project":"DEMO"},"table":"statuses","x":"status","y":"count"}`}
	chartReply := func(answer string) goingtest.Reply {
		return goingtest.Reply{Final: &goingtest.Final{Answer: answer, Block: chart}, Chunk: 5}
	}
	readCall := goingtest.Reply{ToolCalls: []goingtest.ToolCall{{ID: "call_read", Name: going.ReadProgress, Arguments: `{"project":"DEMO"}`}}}
	progress := map[string]going.ReadFunc{going.ReadProgress: func(context.Context, json.RawMessage) (going.Read, error) {
		return going.Read{Tables: map[string][]map[string]any{"statuses": {
			{"status": "in_progress", "count": 3},
			{"status": "done", "count": 2},
		}}}, nil
	}}
	// A share larger than the least prompt lets one call through. The first run spends
	// the rest explicitly below, so the next waits past its 20 s window.
	frozen := time.Now()
	share := 10 * modelpace.Charge(going.LeastCallChars(), 0)
	spendShare := func(t *testing.T, r *windowRun) {
		prior := &answerStream{}
		if err := r.answerer.Run(t.Context(), testReads().request(words, prior), prior.emit); err != nil {
			t.Fatalf("prior Run: %v", err)
		}
		prior.ended(t)
		r.pace.Owe(2 * share)
	}
	for _, c := range []struct {
		name    string
		words   string
		replies []goingtest.Reply
		config  going.AnswererConfig
		// ready readies the run before it begins: what its ending waits on, and the wait that ends
		// its window once the run waits there (windowRun.end).
		ready func(t *testing.T, r *windowRun)
		// want is the error frame's code, empty for a run that answers; calls is the model calls
		// the run makes.
		want  string
		calls int
	}{
		{
			name:    "the pacer cannot fit the call into the time left",
			replies: []goingtest.Reply{answer("The first run's answer.")},
			config:  going.AnswererConfig{Pace: testPace(share, func() time.Time { return frozen })},
			ready:   spendShare,
			want:    contracts.GoingErrorServerBusy,
		},
		{
			name:    "control: the pacer has share left",
			replies: []goingtest.Reply{answer("The first run's answer.")},
			config:  going.AnswererConfig{Pace: testPace(share, func() time.Time { return frozen })},
			calls:   1,
		},
		{
			name:    "a read the model asked for holds past the window",
			words:   chartWords,
			replies: []goingtest.Reply{readCall, chartReply(counts)},
			ready: func(t *testing.T, r *windowRun) {
				begun := make(chan struct{})
				r.request.Reads = map[string]going.ReadFunc{going.ReadProgress: func(ctx context.Context, _ json.RawMessage) (going.Read, error) {
					close(begun)
					<-ctx.Done()
					return going.Read{}, ctx.Err()
				}}
				r.end = func() {
					testwait.Receive(t, "the read to begin", begun)
					r.window.end()
				}
			},
			want:  contracts.GoingErrorServerBusy,
			calls: 1,
		},
		{
			name:    "control: the read answers in time",
			words:   chartWords,
			replies: []goingtest.Reply{readCall, chartReply(counts)},
			ready:   func(_ *testing.T, r *windowRun) { r.request.Reads = progress },
			calls:   2,
		},
		{
			// The check refuses the first reply, which gives no count beside a chart whose read
			// the run has not made, and voids the words that streamed with a replace frame before
			// the run asks again: the window ends at that frame.
			name:    "the window ends before the run's second model call",
			words:   chartWords,
			replies: []goingtest.Reply{chartReply(noCount), readCall, chartReply(counts)},
			ready: func(_ *testing.T, r *windowRun) {
				r.request.Reads = progress
				emit := r.emit
				r.emit = func(event going.Event) error {
					if event.Name == contracts.GoingEventReplace {
						r.window.end()
					}
					return emit(event)
				}
			},
			want:  contracts.GoingErrorServerBusy,
			calls: 1,
		},
		{
			name:    "control: the second model call has time left",
			words:   chartWords,
			replies: []goingtest.Reply{chartReply(noCount), readCall, chartReply(counts)},
			ready:   func(_ *testing.T, r *windowRun) { r.request.Reads = progress },
			calls:   3,
		},
		{
			// goingtest answers the structured attempt's call 400, refusing its response_format,
			// so the run asks again for prose; the window ends as the prose attempt's call reads
			// its credential, the one call the model served before it, so the call is never sent.
			name:    "the window ends before the prose attempt's call",
			replies: []goingtest.Reply{{Final: &goingtest.Final{Answer: "Nobody owns the broadcast order yet."}, RefuseFormat: true}},
			ready: func(t *testing.T, r *windowRun) {
				model := testModel(r.model)
				model.Endpoint.Token = func(ctx context.Context) (string, error) {
					if r.model.Calls() == 1 {
						r.window.end()
					}
					if err := ctx.Err(); err != nil {
						return "", err
					}
					return testBearer, nil
				}
				r.answerer = testAnswerer(t, r.model, going.AnswererConfig{Model: model})
			},
			want:  contracts.GoingErrorServerBusy,
			calls: 1,
		},
		{
			name:    "control: the prose attempt has time left",
			replies: []goingtest.Reply{{Final: &goingtest.Final{Answer: "Nobody owns the broadcast order yet."}, RefuseFormat: true}},
			calls:   2,
		},
		{
			// agentloop waits out no Retry-After past what the window has left, so it hands the
			// 429 back at once.
			name:    "a 429 whose Retry-After lies past the window",
			replies: []goingtest.Reply{{Status: http.StatusTooManyRequests, RetryAfter: "600"}, answer("Nobody owns the broadcast order yet.")},
			want:    contracts.GoingErrorServerBusy,
			calls:   1,
		},
		{
			// The first 429's Retry-After of a second fits the window, so agentloop waits it out
			// and makes its one retry, which the service answers 429 again.
			name: "a 429 that answers the retry after a Retry-After that fit the window",
			replies: []goingtest.Reply{{Status: http.StatusTooManyRequests, RetryAfter: "1"}, {Status: http.StatusTooManyRequests, RetryAfter: "1"},
				answer("Nobody owns the broadcast order yet.")},
			want:  contracts.GoingErrorServerBusy,
			calls: 2,
		},
		{
			name:    "control: the retry after a Retry-After that fits the window answers",
			replies: []goingtest.Reply{{Status: http.StatusTooManyRequests, RetryAfter: "1"}, answer("Nobody owns the broadcast order yet.")},
			calls:   2,
		},
		{
			name:    "the window passed before any model call",
			replies: []goingtest.Reply{answer("Unreachable.")},
			ready: func(t *testing.T, r *windowRun) {
				r.window = newEndableDeadline(t, time.Now().Add(-time.Second))
				r.window.end()
			},
			want: contracts.GoingErrorServerBusy,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			model := goingtest.NewModel(t, c.replies...)
			stream := &answerStream{}
			r := &windowRun{
				model:    model,
				pace:     c.config.Pace,
				answerer: testAnswerer(t, model, c.config),
				request:  testReads().request(cmp.Or(c.words, words), stream),
				window:   newEndableDeadline(t, time.Now().Add(20*time.Second)),
				emit:     stream.emit,
			}
			if c.ready != nil {
				c.ready(t, r)
			}
			before := model.Calls()
			ran := make(chan error, 1)
			go func() { ran <- r.answerer.Run(r.window, r.request, r.emit) }()
			if r.end != nil {
				r.end()
			}
			if err := testwait.Receive(t, "the run to end", ran); err != nil {
				t.Fatalf("Run: %v", err)
			}
			if c.want == "" {
				stream.ended(t)
			} else if got := stream.code(t); got != c.want {
				t.Errorf("error code = %s, want %s", got, c.want)
			}
			if got := model.Calls() - before; got != c.calls {
				t.Errorf("model served %d calls for the run, want %d", got, c.calls)
			}
		})
	}
}

// windowRun is one run of TestARunsWindowEndsItWithTheCodeOfWhatItWaitedOn, which its row readies.
type windowRun struct {
	model    *goingtest.Model
	pace     *modelpace.Caller
	answerer *going.Answerer
	request  going.Request
	window   *endableDeadline
	// emit is what the run emits its frames through: the stream's own, unless the row ends the
	// window at a frame.
	emit func(going.Event) error
	// end waits for what the row ends the window at, then ends it; nil leaves the run to finish.
	end func()
}

// TestTheShortAnswerSaysItWaitsForTheModelService: a short answer whose model call the model
// service answers with a 429 that names 2 s, which agentloop waits out before it makes the call
// again, tells its reader so: the stream carries a wait frame whose until, an RFC 3339 UTC time,
// is the moment the wait ends, 2 s after the 429, then a wait frame with no until once it ended,
// and then the answer's text, of which the wait frames change nothing.
func TestTheShortAnswerSaysItWaitsForTheModelService(t *testing.T) {
	t.Parallel()
	model := goingtest.NewModel(t, goingtest.Reply{Status: http.StatusTooManyRequests, RetryAfter: "2"}, answer("Nobody owns the broadcast order yet."))
	answerer := testAnswerer(t, model, going.AnswererConfig{})
	stream := &answerStream{}
	asked := time.Now()
	if err := answerer.Run(t.Context(), testReads().request("who owns the broadcast order", stream), stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}
	answered := time.Now()
	stream.ended(t)
	names := stream.names()
	var waits []going.WaitData
	text := -1
	for at, event := range stream.events {
		switch event.Name {
		case contracts.GoingEventWait:
			data, ok := event.Data.(going.WaitData)
			if !ok || text >= 0 {
				t.Fatalf("stream %v holds the wait frame %+v, want one of going.WaitData, before the answer's text", names, event.Data)
			}
			waits = append(waits, data)
		case contracts.GoingEventText:
			if text < 0 {
				text = at
			}
		}
	}
	if len(waits) != 2 || waits[0].Until == "" || waits[1].Until != "" || text < 0 {
		t.Fatalf("stream %v holds the wait frames %+v, want one with until, then one with none, then the answer's text", names, waits)
	}
	// The 429 came after asked and its wait ended before answered, and until is written to the
	// second, so it lies between a second after asked and answered.
	until, err := time.Parse(time.RFC3339, waits[0].Until)
	if err != nil || !strings.HasSuffix(waits[0].Until, "Z") || until.Before(asked.Add(time.Second)) || until.After(answered) {
		t.Errorf("the wait frame's until is %q (%v), want an RFC 3339 UTC time 2 s after the 429, between %s and %s", waits[0].Until, err, asked.Add(time.Second), answered)
	}
	if got := stream.answer(); !strings.Contains(got, "broadcast order") {
		t.Errorf("the reader is shown the answer %q, want the model's answer after the wait", got)
	}
}

// TestRunEndsAStoppedRunWithItsStopsCode: a run whose caller cancels its context while the model
// holds the call ends with the code the cancel's cause names (going.Stop), ANSWER_STOPPED where
// the cause names none, and a run whose context passes its deadline ends with
// ANSWER_DID_NOT_ARRIVE: only the deadline is the run running out of time. No model call follows
// either ending.
func TestRunEndsAStoppedRunWithItsStopsCode(t *testing.T) {
	for _, c := range []struct {
		name string
		// ending gives the run's context and ends it once the model holds the call.
		ending func(t *testing.T) (context.Context, func())
		want   string
	}{
		{name: "cancelled with a cause naming a newer question", want: contracts.GoingErrorAnswerSuperseded, ending: func(t *testing.T) (context.Context, func()) {
			ctx, cancel := context.WithCancelCause(t.Context())
			return ctx, func() { cancel(going.Stop{Code: contracts.GoingErrorAnswerSuperseded}) }
		}},
		{name: "cancelled with no cause", want: contracts.GoingErrorAnswerStopped, ending: func(t *testing.T) (context.Context, func()) {
			ctx, cancel := context.WithCancelCause(t.Context())
			return ctx, func() { cancel(nil) }
		}},
		{name: "past its deadline", want: contracts.GoingErrorAnswerDidNotArrive, ending: func(t *testing.T) (context.Context, func()) {
			ctx := newEndableDeadline(t, time.Now().Add(20*time.Second))
			return ctx, ctx.end
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			model := goingtest.NewModel(t, goingtest.Reply{Silent: true})
			answerer := testAnswerer(t, model, going.AnswererConfig{})
			stream := &answerStream{}
			ctx, end := c.ending(t)
			ran := make(chan error, 1)
			go func() {
				ran <- answerer.Run(ctx, testReads().request("who owns the broadcast order", stream), stream.emit)
			}()
			testwait.Eventually(t, "the model to take the run's call", func() bool { return model.Calls() == 1 })
			end()
			if err := testwait.Receive(t, "the run to end once its context has", ran); err != nil {
				t.Fatalf("Run: %v", err)
			}
			if got := stream.code(t); got != c.want {
				t.Errorf("error code = %s, want %s", got, c.want)
			}
			if got := model.Calls(); got != 1 {
				t.Errorf("model served %d calls, want the one its ending stopped", got)
			}
		})
	}
}

// endableDeadline is a context whose deadline its test ends: Deadline answers at, and once end is
// called Done is closed and Err answers context.DeadlineExceeded, as a context past its deadline
// does, with no clock deciding the moment. The test's end ends it too.
type endableDeadline struct {
	context.Context
	at   time.Time
	done chan struct{}
	once sync.Once
	// mu guards ended and after, the functions AfterFunc has yet to run, by the key the stop
	// AfterFunc answers deletes each by; next is the key of the next.
	mu    sync.Mutex
	ended bool
	after map[int]func()
	next  int
}

func newEndableDeadline(t *testing.T, at time.Time) *endableDeadline {
	d := &endableDeadline{Context: context.Background(), at: at, done: make(chan struct{})}
	t.Cleanup(d.end)
	return d
}

func (d *endableDeadline) Deadline() (time.Time, bool) { return d.at, true }

func (d *endableDeadline) Done() <-chan struct{} { return d.done }

func (d *endableDeadline) Err() error {
	select {
	case <-d.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// AfterFunc runs f as end ends the deadline, on end's own goroutine, or at once on a goroutine of
// its own where end already has. The context package asks a parent for this method, so a context
// made from this one is ended within end, before end returns, rather than by a goroutine of the
// context package's own some moment later: a run whose window the test ends between two of its
// steps finds it ended at the next. stop keeps f from running, and reports whether it did.
func (d *endableDeadline) AfterFunc(f func()) (stop func() bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ended {
		go f()
		return func() bool { return false }
	}
	if d.after == nil {
		d.after = make(map[int]func())
	}
	key := d.next
	d.next++
	d.after[key] = f
	return func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		_, waiting := d.after[key]
		delete(d.after, key)
		return waiting
	}
}

// end ends the deadline: Done is closed first, so each function AfterFunc arranged reads the
// context ended, and then each runs.
func (d *endableDeadline) end() {
	d.once.Do(func() {
		close(d.done)
		d.mu.Lock()
		d.ended = true
		after := d.after
		d.after = nil
		d.mu.Unlock()
		for _, f := range after {
			f()
		}
	})
}

// deadlineTransport records the deadline each model call's request is sent under, read where the
// HTTP client sends it, after every bound the run and the client put on their caller's context.
type deadlineTransport struct {
	base      http.RoundTripper
	mu        sync.Mutex
	deadlines []time.Time
	unbounded int
}

func (d *deadlineTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	at, bounded := request.Context().Deadline()
	d.mu.Lock()
	if bounded {
		d.deadlines = append(d.deadlines, at)
	} else {
		d.unbounded++
	}
	d.mu.Unlock()
	return d.base.RoundTrip(request)
}

// sent answers the deadlines recorded so far, and how many requests carried none.
func (d *deadlineTransport) sent() ([]time.Time, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.deadlines), d.unbounded
}

// TestARunsEstimateCountsTheToolsItSends: what the quota charges a run's model call before it is
// made is a quarter of the characters the call sends - its messages, the system prompt among
// them, and each tool's name, description and argument schema, as the model got them. Of a share
// of twice that, two runs of the same question each make their call; of a share a token short of
// it, the second run is refused SERVER_BUSY, and makes none. The pacer's clock
// stands an hour ahead, so the share earns nothing back, and a call it cannot pace at once would
// wait past the run's window.
func TestARunsEstimateCountsTheToolsItSends(t *testing.T) {
	const words = "who owns the broadcast order"
	probe := goingtest.NewModel(t, answer("The probe's answer."))
	stream := &answerStream{}
	if err := testAnswerer(t, probe, going.AnswererConfig{}).Run(t.Context(), testReads().request(words, stream), stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}
	stream.ended(t)
	requests := probe.Requests()
	if len(requests) != 1 {
		t.Fatalf("model served %d calls, want 1", len(requests))
	}
	var body struct {
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
		Tools []struct {
			Function struct {
				Name        string          `json:"name"`
				Description string          `json:"description"`
				Parameters  json.RawMessage `json:"parameters"`
			} `json:"function"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(requests[0].Body, &body); err != nil {
		t.Fatalf("the call's body does not read: %v", err)
	}
	messages, tools := 0, 0
	for _, message := range body.Messages {
		var text string
		if json.Unmarshal(message.Content, &text) == nil {
			messages += len(text)
			continue
		}
		var parts []struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(message.Content, &parts); err != nil {
			t.Fatalf("a message's content %s reads as neither text nor parts: %v", message.Content, err)
		}
		for _, part := range parts {
			messages += len(part.Text)
		}
	}
	for _, tool := range body.Tools {
		tools += len(tool.Function.Name) + len(tool.Function.Description) + len(tool.Function.Parameters)
	}
	if len(body.Tools) == 0 {
		t.Fatal("the call sent no tool, want the search")
	}
	estimate := (messages + tools) / 4
	ahead := time.Now().Add(time.Hour)
	for _, c := range []struct {
		name         string
		share, calls int
	}{
		{name: "a share of two calls' estimates", share: 2 * estimate, calls: 2},
		{name: "a share a token short of two calls' estimates", share: 2*estimate - 1, calls: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			model := goingtest.NewModel(t, answer("An answer."))
			answerer := testAnswerer(t, model, going.AnswererConfig{Pace: testPace(c.share, func() time.Time { return ahead })})
			for range 2 {
				stream := &answerStream{}
				if err := answerer.Run(t.Context(), testReads().request(words, stream), stream.emit); err != nil {
					t.Fatalf("Run: %v", err)
				}
			}
			if got := model.Calls(); got != c.calls {
				t.Errorf("model served %d calls, want %d: each call is charged a quarter of the %d characters of its messages and the %d of its tools, %d tokens, of a share of %d",
					got, c.calls, messages, tools, estimate, c.share)
			}
		})
	}
}

// TestEachCallIsChargedWhatItSpentPastItsDraw: a run's model call that spends more tokens than the
// quota drew for it - its prompt and its reply, with the reasoning a provider counts apart from
// the completion tokens - is charged the rest as it ends, and the next run waits for it. Of a
// share of 100,000 tokens a minute, a call that spent 200,000, 139,000 of them reasoning the
// provider counts apart, leaves the next run a minute's wait, which the 10 s its caller's context
// leaves it cannot hold, so it ends SERVER_BUSY and makes no call. A call
// that spent 61,000, its reasoning among its completion tokens, leaves the next run room, and it
// makes its call. The pacer's clock stands still, so the share earns nothing back.
func TestEachCallIsChargedWhatItSpentPastItsDraw(t *testing.T) {
	for _, c := range []struct {
		name, usage string
		calls       int
	}{
		{
			name:  "reasoning counted apart, past the share",
			usage: `{"prompt_tokens":60000,"completion_tokens":1000,"total_tokens":200000,"completion_tokens_details":{"reasoning_tokens":139000}}`,
			calls: 1,
		},
		{
			name:  "reasoning among the completion tokens, within the share",
			usage: `{"prompt_tokens":60000,"completion_tokens":1000,"total_tokens":61000,"completion_tokens_details":{"reasoning_tokens":984}}`,
			calls: 2,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			frozen := time.Now()
			reply := answer("An answer.")
			reply.Usage = json.RawMessage(c.usage)
			model := goingtest.NewModel(t, reply)
			answerer := testAnswerer(t, model, going.AnswererConfig{Pace: testPace(100_000, func() time.Time { return frozen })})
			first := &answerStream{}
			if err := answerer.Run(t.Context(), testReads().request("who owns the broadcast order", first), first.emit); err != nil {
				t.Fatalf("Run: %v", err)
			}
			first.ended(t)
			second := &answerStream{}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			if err := answerer.Run(ctx, testReads().request("who owns the broadcast order now", second), second.emit); err != nil {
				t.Fatalf("Run: %v", err)
			}
			if c.calls == 1 {
				if got := second.code(t); got != contracts.GoingErrorServerBusy {
					t.Errorf("the second run ended with %s, want %s", got, contracts.GoingErrorServerBusy)
				}
			} else {
				second.ended(t)
			}
			if got := model.Calls(); got != c.calls {
				t.Errorf("model served %d calls, want %d", got, c.calls)
			}
		})
	}
}

// TestRunFailsWhenTheModelRefusesTheCall: a model service that answers a status other than a
// 400 ends the run with the failure code, with no fallback, and the reader is told nothing the
// service said.
func TestRunFailsWhenTheModelRefusesTheCall(t *testing.T) {
	model := goingtest.NewModel(t, goingtest.Reply{Status: http.StatusUnauthorized})
	answerer := testAnswerer(t, model, going.AnswererConfig{})
	stream := &answerStream{}

	if err := answerer.Run(t.Context(), testReads().request("who owns the broadcast order", stream), stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if got := stream.code(t); got != contracts.GoingErrorAnswerFailed {
		t.Errorf("error code = %s, want %s", got, contracts.GoingErrorAnswerFailed)
	}
	if got := model.Calls(); got != 2 {
		t.Errorf("model served %d calls, want 2: the transport's one resend of a 401, and no prose fallback, since a 401 is no refusal of the structured output", got)
	}
	if _, known := answerer.Blocks(); known {
		t.Error("Blocks is known after a 401, want unknown")
	}
}

// TestRunFailsWhenTheStoreCannotBeRead: the seeding search is a store read, and a store that
// cannot answer it ends the run with the failure code.
func TestRunFailsWhenTheStoreCannotBeRead(t *testing.T) {
	model := goingtest.NewModel(t, answer("An answer nobody will see."))
	answerer := testAnswerer(t, model, going.AnswererConfig{})
	stream := &answerStream{}
	search := testReads()
	search.err = errors.New("the store refused this read")

	if err := answerer.Run(t.Context(), search.request("who owns the broadcast order", stream), stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if got := stream.code(t); got != contracts.GoingErrorAnswerFailed {
		t.Errorf("error code = %s, want %s", got, contracts.GoingErrorAnswerFailed)
	}
	if got := model.Calls(); got != 0 {
		t.Errorf("model served %d calls, want none: there was nothing to show it", got)
	}
}

// TestRunEndsWhenAToolsSearchCannotBeRead: a search the model asked for that the store could not
// serve ends the run there, with the failure code and no further model call. The run must not do
// both: stream the answer a further call would write and then disown it with ANSWER_FAILED.
func TestRunEndsWhenAToolsSearchCannotBeRead(t *testing.T) {
	model := goingtest.NewModel(t,
		searchCall("call_1", "who owns it"),
		answer("An answer nobody should ever be written."),
	)
	answerer := testAnswerer(t, model, going.AnswererConfig{})
	stream := &answerStream{}
	search := testReads()
	// The run's own seeding search is served; the one the model asks for is not.
	search.served = 1
	search.err = errors.New("the store refused this read")

	if err := answerer.Run(t.Context(), search.request("who owns the broadcast order", stream), stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if got := stream.code(t); got != contracts.GoingErrorAnswerFailed {
		t.Errorf("error code = %s, want %s", got, contracts.GoingErrorAnswerFailed)
	}
	if got := model.Calls(); got != 1 {
		t.Errorf("model served %d calls, want the one turn that called the tool: the run ended on that search", got)
	}
	if got := stream.count(contracts.GoingEventText); got != 0 {
		t.Errorf("stream holds %d text events, want none: the run ended before any answer was written", got)
	}
}

// TestRunEndsOnTheFirstFailedReadOfATurnsCalls: a turn that calls the tool twice and whose first
// search the store could not serve ends on that read - the reader is told ANSWER_FAILED, the
// second call is never run, and the store's own error is logged once. The second search would
// run under the context the first one ended, so it could only answer context.Canceled: a run
// that let it would tell the reader its answer did not arrive in time, which is not what
// happened, and would say nothing at all about the store.
func TestRunEndsOnTheFirstFailedReadOfATurnsCalls(t *testing.T) {
	var logged bytes.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	model := goingtest.NewModel(t,
		goingtest.Reply{ToolCalls: []goingtest.ToolCall{
			{ID: "call_1", Name: contracts.GoingSearchTool, Arguments: `{"q":"who owns it"}`},
			{ID: "call_2", Name: contracts.GoingSearchTool, Arguments: `{"q":"and who answers it"}`},
		}},
		answer("An answer nobody should ever be written."),
	)
	answerer := testAnswerer(t, model, going.AnswererConfig{})
	stream := &answerStream{}
	search := testReads()
	// The run's own seeding search is served; both searches of the turn after it are not.
	search.served = 1
	search.err = errors.New("the store refused this read")

	if err := answerer.Run(t.Context(), search.request("who owns the broadcast order", stream), stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if got := stream.code(t); got != contracts.GoingErrorAnswerFailed {
		t.Errorf("error code = %s, want %s: the store failed, the run did not run out of time", got, contracts.GoingErrorAnswerFailed)
	}
	if len(search.queries) != 2 {
		t.Errorf("searches = %q, want the seeding search and the first of the turn's two calls", search.queries)
	}
	if got := model.Calls(); got != 1 {
		t.Errorf("model served %d calls, want the one turn that called the tool: the run ended on that search", got)
	}
	if got := strings.Count(logged.String(), search.err.Error()); got != 1 {
		t.Errorf("the store's error is logged %d times in %q, want once", got, logged.String())
	}
}

// TestRunGivesAHitPastTheRuneBudgetNoBody: the bodies are spent in rank order against the run's
// one budget of contracts.GoingRequestRuneMax runes, and the hit past it still reaches the model
// with its kind, its id and its title - what the model received is what the test asserts.
func TestRunGivesAHitPastTheRuneBudgetNoBody(t *testing.T) {
	const marker = "marker-of-item-"
	// One hit more than the budget has room for, each body cut to the per-hit cap as the caller
	// hands them over.
	count := contracts.GoingRequestRuneMax/contracts.GoingHitRuneMax + 1
	search := &reads{bodies: make(map[string]string, count)}
	for i := range count {
		hit := going.Hit{
			Kind:  "issue",
			ID:    fmt.Sprintf("DEMO-%d", 2000+i),
			Title: fmt.Sprintf("the item ranked %d", i),
			Href:  fmt.Sprintf("/issues/DEMO-%d", 2000+i),
		}
		search.hits = append(search.hits, hit)
		body := fmt.Sprintf("%s%d.", marker, i)
		search.bodies[hit.Key()] = body + strings.Repeat("x", contracts.GoingHitRuneMax-len(body))
	}
	model := goingtest.NewModel(t, answer("Dispatch holds no answer to that question."))
	answerer := testAnswerer(t, model, going.AnswererConfig{})
	stream := &answerStream{}

	if err := answerer.Run(t.Context(), search.request("what do the ranked items say", stream), stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}

	stream.terminal(t)
	requests := model.Requests()
	if len(requests) != 1 {
		t.Fatalf("model served %d calls, want 1", len(requests))
	}
	var asked string
	for _, message := range requests[0].Messages {
		if message.Role == "user" {
			asked = message.Content
		}
	}
	last := search.hits[count-1]
	if !strings.Contains(asked, last.ID) || !strings.Contains(asked, last.Title) {
		t.Errorf("the model was not given %s %q at all; it must be named with no body", last.ID, last.Title)
	}
	if got := fmt.Sprintf("%s%d.", marker, count-1); strings.Contains(asked, got) {
		t.Errorf("the model was given the body %q of the hit past the run's rune budget", got)
	}
	if got := fmt.Sprintf("%s%d.", marker, count-2); !strings.Contains(asked, got) {
		t.Errorf("the model was not given the body %q, which the budget had room for", got)
	}
}

// TestRunHandsBackTheStreamWritersFailure: the writer's failure is the one failure Run reports to
// its caller, whether it comes on the first frame or on the last, and nothing is emitted after it.
func TestRunHandsBackTheStreamWritersFailure(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stream *answerStream
	}{
		{"on the first frame", &answerStream{failAt: 1}},
		{"on the terminal frame", &answerStream{failName: contracts.GoingEventEnd}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := goingtest.NewModel(t, goingtest.Reply{
				Final: &goingtest.Final{Answer: fmt.Sprintf("It is on [%s](%s).", routeHit.Title, routeHit.Href)},
				Chunk: 5,
			})
			answerer := testAnswerer(t, model, going.AnswererConfig{})

			err := answerer.Run(t.Context(), testReads().request("who owns the broadcast order", tc.stream), tc.stream.emit)

			if !errors.Is(err, errStreamWriter) {
				t.Fatalf("Run = %v, want the stream writer's own failure", err)
			}
			for _, event := range tc.stream.events {
				if event.Terminal() {
					t.Errorf("stream holds the terminal event %s, which the writer never took: %v", event.Name, tc.stream.names())
				}
			}
		})
	}
}

// The mandatory rules and search argument schema set the actual lower bound. A shortest real
// run is still larger, and a quota of just that least serves no call.
func TestNoCallFitsAQuotaOfTheLeastACallIsCharged(t *testing.T) {
	run := func(quota int) (*goingtest.Model, *answerStream) {
		t.Helper()
		model := goingtest.NewModel(t, answer("Dispatch holds no answer to that question."))
		a := testAnswerer(t, model, going.AnswererConfig{Pace: testPace(quota, nil)})
		stream := &answerStream{}
		if err := a.Run(t.Context(), (&reads{}).request("port", stream), stream.emit); err != nil {
			t.Fatalf("Run: %v", err)
		}
		return model, stream
	}
	served, stream := run(testTokensPerMinute)
	stream.ended(t)
	if served.Calls() != 1 {
		t.Fatalf("the shortest run made %d calls, want one", served.Calls())
	}
	request := served.Requests()[0]
	var messages []agentloop.Message
	for _, message := range request.Messages {
		messages = append(messages, agentloop.Message{Role: agentloop.Role(message.Role), Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: message.Content}}})
	}
	var tools []agentloop.Tool
	for _, tool := range request.Tools {
		schema, err := json.Marshal(tool.Parameters)
		if err != nil {
			t.Fatal(err)
		}
		tools = append(tools, agentloop.Tool{Name: tool.Name, Description: tool.Description, Schema: schema})
	}
	shortest := modelpace.Charge(going.PromptChars("", messages, tools), 0)
	least := modelpace.Charge(going.LeastCallChars(), 0)
	if shortest <= least {
		t.Fatalf("the shortest call costs %d, want more than its mandatory %d", shortest, least)
	}
	if refused, stream := run(least); refused.Calls() != 0 || stream.code(t) != contracts.GoingErrorServerBusy {
		t.Errorf("a quota of the least charge: %d calls, code %s, want none and SERVER_BUSY", refused.Calls(), stream.code(t))
	}
	if served, stream := run(shortest); served.Calls() != 1 {
		t.Errorf("a quota of the shortest real call: %d calls, want one", served.Calls())
	} else {
		stream.ended(t)
	}
}

// An agentloop resend is another HTTP attempt, so it must reserve another prompt before
// reading its credential. Another server caller can spend only what both attempts left.
func TestEachHTTPAttemptOfTheAnswererChargesTheSharedQuota(t *testing.T) {
	t.Parallel()
	const quota = testTokensPerMinute
	ahead := time.Now().Add(time.Hour)
	pacer := modelpace.New(modelpace.Config{Now: func() time.Time { return ahead }})
	key := modelpace.Deployment{Name: "chat"}
	answerPace := pacer.Join(modelpace.Share{Deployment: key, TokensPerMinute: quota, StatesQuota: true})
	groupPace := pacer.Join(modelpace.Share{Deployment: key, TokensPerMinute: quota})
	model := goingtest.NewModel(t, goingtest.Reply{Status: http.StatusUnauthorized}, answer("An answer after the credential was read again."))
	estimate := 0
	a := testAnswerer(t, model, going.AnswererConfig{
		Pace: answerPace,
		Loop: func(ctx context.Context, call agentloop.Request) (agentloop.Result, error) {
			estimate = modelpace.Charge(going.PromptChars(call.System, call.Input, call.Tools), 0)
			return agentloop.Run(ctx, call)
		},
	})
	stream := &answerStream{}
	if err := a.Run(t.Context(), testReads().request("who owns the broadcast order", stream), stream.emit); err != nil {
		t.Fatal(err)
	}
	stream.ended(t)
	if model.Calls() != 2 || estimate <= 0 || 2*estimate >= quota {
		t.Fatalf("%d calls, prompt estimate %d, quota %d: want two attempts that fit together", model.Calls(), estimate, quota)
	}
	short, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := groupPace.Wait(short, quota-2*estimate); err != nil {
		t.Fatalf("the attempts charged more than two estimates: %v", err)
	}
	if err := groupPace.Wait(short, 1); !errors.Is(err, modelpace.ErrPastDeadline) {
		t.Errorf("another caller spent past both attempts' remainder: %v, want the shared quota's refusal", err)
	}
}
