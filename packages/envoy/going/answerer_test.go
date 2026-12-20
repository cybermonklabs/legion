package going_test

import (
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

// TestTheSystemMessageIsComposedOfTheRulesOfTheReadsTheRequestHolds: a run whose caller lets it
// read nothing, as the going-request route's at this head, is sent answerRules alone, so it is told
// of no read it is not offered; a run that holds a read is sent readRules after them, and one that
// holds the roster rosterRule after those. The test holds the composition and reads none of the
// rules' words.
func TestTheSystemMessageIsComposedOfTheRulesOfTheReadsTheRequestHolds(t *testing.T) {
	t.Parallel()
	noop := func(context.Context, json.RawMessage) (going.Read, error) { return going.Read{}, nil }
	for _, c := range []struct {
		name  string
		reads map[string]going.ReadFunc
		want  string
	}{
		{name: "no read held", want: going.AnswerRules},
		{name: "a read held", reads: map[string]going.ReadFunc{going.ReadProgress: noop}, want: going.AnswerRules + "\n" + going.ReadRules},
		{name: "the roster held", reads: map[string]going.ReadFunc{going.ReadRoster: noop}, want: going.AnswerRules + "\n" + going.ReadRules + "\n" + going.RosterRule},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			model := goingtest.NewModel(t, answer("Dispatch holds no answer to that question."))
			answerer := testAnswerer(t, model, going.AnswererConfig{})
			stream := &answerStream{}
			request := testReads().request("who owns the broadcast order", stream)
			request.Reads = c.reads
			if err := answerer.Run(t.Context(), request, stream.emit); err != nil {
				t.Fatalf("Run: %v", err)
			}
			if system := model.Requests()[0].Messages[0].Content; system != c.want {
				t.Errorf("the system message is not the rules of the reads the request holds, in order:\n%s\nwant\n%s", system, c.want)
			}
		})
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

// TestAStructuredCallRefusedWithA400IsOneOfTheRunsCalls: the structured request a service refuses
// with a 400 is a call the run made, so the prose attempt after it has what is left of
// contracts.GoingModelCallMax and no more, even where its model keeps searching (R15).
func TestAStructuredCallRefusedWithA400IsOneOfTheRunsCalls(t *testing.T) {
	t.Parallel()
	search := func(id string) goingtest.Reply {
		return goingtest.Reply{ToolCalls: []goingtest.ToolCall{{ID: id, Name: contracts.GoingSearchTool, Arguments: `{"q":"broadcast order"}`}}}
	}
	model := goingtest.NewModel(t,
		goingtest.Reply{Status: http.StatusBadRequest, Message: "response_format is not supported by this model"},
		search("call_1"), search("call_2"), search("call_3"),
		goingtest.Reply{Final: &goingtest.Final{Answer: "Dispatch holds no answer to that question."}},
	)
	answerer := testAnswerer(t, model, going.AnswererConfig{})
	stream := &answerStream{}
	if err := answerer.Run(t.Context(), testReads().request("who owns the broadcast order", stream), stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}
	stream.ended(t)
	if got := len(model.Requests()); got != contracts.GoingModelCallMax {
		t.Fatalf("the model served %d calls, want %d: the refused structured call and the prose attempt's %d", got, contracts.GoingModelCallMax, contracts.GoingModelCallMax-1)
	}
}

// TestARefusalOnTheRunsLastCallEndsTheRunAnswerFailed: a structured call the service refuses on
// the run's last model call - with a 400, or with a reply that does not fit the schema - leaves no
// call to ask for prose with, so the run ends ANSWER_FAILED, as it does where the service refuses
// the prose call that follows the same refusal one call earlier (the control), and logs no prose
// answer it never asks for.
func TestARefusalOnTheRunsLastCallEndsTheRunAnswerFailed(t *testing.T) {
	search := func(id string) goingtest.Reply {
		return goingtest.Reply{ToolCalls: []goingtest.ToolCall{{ID: id, Name: contracts.GoingSearchTool, Arguments: `{"q":"broadcast order"}`}}}
	}
	refused := goingtest.Reply{Status: http.StatusBadRequest,
		Message: "The response was filtered due to the prompt triggering the content management policy."}
	malformed := goingtest.Reply{Text: "The broadcast order is settled."}
	for _, c := range []struct {
		name    string
		replies []goingtest.Reply
		// prose says the run's last call asked for prose.
		prose bool
	}{
		{"a 400 on the last call", []goingtest.Reply{search("call_1"), search("call_2"), search("call_3"), refused}, false},
		{"a reply that does not fit on the last call", []goingtest.Reply{search("call_1"), search("call_2"), search("call_3"), malformed}, false},
		{"a 400 one call earlier, then on the prose call", []goingtest.Reply{search("call_1"), search("call_2"), refused, refused}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var logged logtest.Buffer
			logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
			model := goingtest.NewModel(t, c.replies...)
			answerer := testAnswerer(t, model, going.AnswererConfig{})
			stream := &answerStream{}
			if err := answerer.Run(t.Context(), testReads().request("who owns the broadcast order", stream), stream.emit); err != nil {
				t.Fatalf("Run: %v", err)
			}
			if got := stream.code(t); got != contracts.GoingErrorAnswerFailed {
				t.Errorf("error code = %s, want %s: the service refused the run's last call", got, contracts.GoingErrorAnswerFailed)
			}
			requests := model.Requests()
			if len(requests) != contracts.GoingModelCallMax {
				t.Fatalf("the model served %d calls, want %d", len(requests), contracts.GoingModelCallMax)
			}
			if structured := requests[len(requests)-1].Structured(); structured == c.prose {
				t.Errorf("the last call asked for a structured reply: %v, want %v", structured, !c.prose)
			}
			if inProse := strings.Contains(logged.String(), "in prose"); inProse != c.prose {
				t.Errorf("the log says the run answers in prose: %v, want %v:\n%s", inProse, c.prose, logged.String())
			}
		})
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
		unchecked = going.UncheckedAnswer
	)
	// countsToRead is the sentence the run asks again with, for the number no read returned.
	countsToRead := fmt.Sprintf(going.CountsBeforeRead, going.ReadProgress)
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
// whose model serves no structured output pays one call an answer and not two.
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
	// A share larger than the least prompt lets one call through. The first run's share is then
	// spent past its whole, as debt a settlement takes (modelpace.Reservation.Settle), so the next
	// waits past its 20 s window.
	frozen := time.Now()
	share := 10 * modelpace.Charge(going.LeastCallChars(), 0)
	spendShare := func(t *testing.T, r *windowRun) {
		prior := &answerStream{}
		if err := r.answerer.Run(t.Context(), testReads().request(words, prior), prior.emit); err != nil {
			t.Fatalf("prior Run: %v", err)
		}
		prior.ended(t)
		spend, err := r.pace.Reserve(t.Context(), 0, 0)
		if err != nil {
			t.Fatalf("reserve nothing on the spent share: %v", err)
		}
		spend.Settle(2 * share)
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

// TestRunEndsARunPastItsDeadlineWithItsCode: a run whose context passes its deadline while the
// model holds the call ends with ANSWER_DID_NOT_ARRIVE, and no model call follows that ending.
func TestRunEndsARunPastItsDeadlineWithItsCode(t *testing.T) {
	for _, c := range []struct {
		name string
		// ending gives the run's context and ends it once the model holds the call.
		ending func(t *testing.T) (context.Context, func())
		want   string
	}{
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

// TestACallThatSpentLessThanItsDrawGivesTheRestBack: a run's model call whose provider reports it
// spent fewer tokens than the quota drew for it gives the rest back as it ends
// (modelpace.Reservation.Settle), so of a share of one and a half calls' draws a second run of the
// same question makes its call too. A call whose provider reports no usage keeps its whole draw,
// since what it spent is then unknown, so there the second run cannot be paced inside the 10 s its
// caller's context leaves it: it ends SERVER_BUSY and makes no call. The pacer's clock stands
// still, so the share earns nothing back.
func TestACallThatSpentLessThanItsDrawGivesTheRestBack(t *testing.T) {
	const words = "who owns the broadcast order"
	estimate := 0
	probe := goingtest.NewModel(t, answer("The probe's answer."))
	probed := &answerStream{}
	measured := testAnswerer(t, probe, going.AnswererConfig{Loop: func(ctx context.Context, call agentloop.Request) (agentloop.Result, error) {
		estimate = modelpace.Charge(going.PromptChars(call.System, call.Input, call.Tools), 0)
		return agentloop.Run(ctx, call)
	}})
	if err := measured.Run(t.Context(), testReads().request(words, probed), probed.emit); err != nil {
		t.Fatalf("probe Run: %v", err)
	}
	probed.ended(t)
	const spent = 15
	if estimate <= 2*spent {
		t.Fatalf("a call's draw is %d tokens, want more than twice the %d the reply below reports spent", estimate, spent)
	}
	for _, c := range []struct {
		name  string
		usage json.RawMessage
		calls int
	}{
		{name: "the provider reported 15 tokens", usage: json.RawMessage(`{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}`), calls: 2},
		{name: "the provider reported no usage", calls: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			frozen := time.Now()
			reply := answer("An answer.")
			reply.Usage = c.usage
			model := goingtest.NewModel(t, reply)
			answerer := testAnswerer(t, model, going.AnswererConfig{Pace: testPace(estimate+estimate/2, func() time.Time { return frozen })})
			first := &answerStream{}
			if err := answerer.Run(t.Context(), testReads().request(words, first), first.emit); err != nil {
				t.Fatalf("Run: %v", err)
			}
			first.ended(t)
			second := &answerStream{}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			if err := answerer.Run(ctx, testReads().request(words, second), second.emit); err != nil {
				t.Fatalf("Run: %v", err)
			}
			if c.calls == 1 {
				if got := second.code(t); got != contracts.GoingErrorServerBusy {
					t.Errorf("the second run ended with %s, want %s: the first call keeps its whole draw of %d", got, contracts.GoingErrorServerBusy, estimate)
				}
			} else {
				second.ended(t)
			}
			if got := model.Calls(); got != c.calls {
				t.Errorf("model served %d calls, want %d, of a share of %d and draws of %d", got, c.calls, estimate+estimate/2, estimate)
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
	var logged logtest.Buffer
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
	if _, err := groupPace.Reserve(short, 0, quota-2*estimate); err != nil {
		t.Fatalf("the attempts charged more than two estimates: %v", err)
	}
	if _, err := groupPace.Reserve(short, 0, 1); !errors.Is(err, modelpace.ErrPastDeadline) {
		t.Errorf("another caller spent past both attempts' remainder: %v, want the shared quota's refusal", err)
	}
}

// TestAnAttemptWhoseCredentialCouldNotBeReadGivesItsChargeBack: an HTTP attempt the pacer served
// but whose credential could not be read is never sent, so it gives its whole reservation back at
// once (modelpace.Reservation.Settle with nothing): the run sends the model no call, and another
// caller of the deployment can then take the whole quota. The pacer's clock stands an hour ahead,
// so the quota earns nothing back.
func TestAnAttemptWhoseCredentialCouldNotBeReadGivesItsChargeBack(t *testing.T) {
	t.Parallel()
	const quota = testTokensPerMinute
	ahead := time.Now().Add(time.Hour)
	pacer := modelpace.New(modelpace.Config{Now: func() time.Time { return ahead }})
	key := modelpace.Deployment{Name: "chat"}
	answerPace := pacer.Join(modelpace.Share{Deployment: key, TokensPerMinute: quota, StatesQuota: true})
	groupPace := pacer.Join(modelpace.Share{Deployment: key, TokensPerMinute: quota})
	model := goingtest.NewModel(t, answer("An answer no attempt is sent for."))
	unread := testModel(model)
	var reads atomic.Int32
	unread.Endpoint.Token = func(context.Context) (string, error) {
		reads.Add(1)
		return "", errors.New("the credential could not be read")
	}
	stream := &answerStream{}
	a := testAnswerer(t, model, going.AnswererConfig{Model: unread, Pace: answerPace})
	if err := a.Run(t.Context(), testReads().request("who owns the broadcast order", stream), stream.emit); err != nil {
		t.Fatal(err)
	}
	if reads.Load() == 0 || model.Calls() != 0 {
		t.Fatalf("%d credential reads and %d calls, want the credential asked for and no call sent", reads.Load(), model.Calls())
	}
	short, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := groupPace.Reserve(short, 0, quota); err != nil {
		t.Errorf("another caller asking the whole quota after %d unsent attempts: %v, want it served, since each gave its charge back", reads.Load(), err)
	}
}

// TestTheOutcomeCountsTheRunsCallsSearchesAndSeed: a run tells its caller what the card's
// readings need of it beside its usage: its model calls, a refused first reply and the ask again
// counted both; its searches, the seeding search one; its first model call's usage alone, with the
// prompt tokens its provider served from the cache; and the characters of each body the seed gave
// the first call, in the seed's rank order, as cut.
func TestTheOutcomeCountsTheRunsCallsSearchesAndSeed(t *testing.T) {
	t.Parallel()
	model := goingtest.NewModel(t,
		goingtest.Reply{Final: &goingtest.Final{Answer: "DEMO has 42 issues."},
			Usage: json.RawMessage(`{"prompt_tokens":1200,"completion_tokens":40,"total_tokens":1240,"prompt_tokens_details":{"cached_tokens":800}}`)},
		goingtest.Reply{Final: &goingtest.Final{Answer: "The DEMO project's issues are in its list."},
			Usage: json.RawMessage(`{"prompt_tokens":1300,"completion_tokens":20,"total_tokens":1320}`)},
	)
	answerer := testAnswerer(t, model, going.AnswererConfig{})
	stream := &answerStream{}
	reads := testReads()
	if err := answerer.Run(t.Context(), reads.request("Show a chart of the DEMO project's issues by status.", stream), stream.emit); err != nil {
		t.Fatalf("Run: %v", err)
	}
	stream.ended(t)
	if calls := len(model.Requests()); calls != 2 {
		t.Fatalf("the model served %d calls, want the refused reply and the ask again", calls)
	}
	outcome := stream.reported(t)
	if outcome.ModelCalls != 2 || outcome.Searches != 1 {
		t.Errorf("the outcome counts %d model calls and %d searches, want 2 and 1", outcome.ModelCalls, outcome.Searches)
	}
	if first := outcome.FirstCall; first.Input != 400 || first.CacheRead != 800 || !first.Metered || outcome.Usage.Input != 1700 {
		t.Errorf("the first call's usage is %+v and the run's %+v, want the first call alone: 400 input and 800 read from the cache", first, outcome.Usage)
	}
	want := []int{
		len([]rune(reads.bodies[routeHit.Key()])), len([]rune(reads.bodies[planHit.Key()])),
	}
	if !slices.Equal(outcome.SeedBodyChars, want) {
		t.Errorf("the seed's bodies are %v characters, want %v, in the seed's order", outcome.SeedBodyChars, want)
	}
}
