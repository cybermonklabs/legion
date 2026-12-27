package modelcall

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

func request() Request {
	return Request{
		System: "You are a worker.",
		Input:  []agentloop.Message{{Role: agentloop.User, Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: "List the files."}}}},
		Tools: []agentloop.ToolSpec{{Name: "bash", Description: "Runs a command.",
			Schema: json.RawMessage(`{"type":"object","properties":{"command":{"type":"string"}},"required":["command"]}`)}},
		OutputTokens: 1024,
		Time:         time.Minute,
	}
}

// TestACutStreamFallsBackToTheNextModel calls a model whose stream breaks part way, then the
// definition's next model, through agentloop.Call against two Anthropic stand-ins: the first
// attempt is recorded with its fault and no items before the second is made, the reply is the
// second model's with its tool call unrun, and each attempt has a span naming the session.
func TestACutStreamFallsBackToTheNextModel(t *testing.T) {
	t.Parallel()
	cut := newStandIn(t, cutMidReply("m1"))
	answers := newStandIn(t, textAndCall("m2-served"))
	_, routes := deployment(t, cut, answers)

	spans := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	session := Session{ID: uuid.New(), Root: uuid.New(), Agent: "worker"}
	client := Client{Tracer: provider.Tracer("test"), Session: session}

	var recorded []event.Event
	var requestsAtRecord []int
	out, err := client.Call(t.Context(), routes, 0, same(request()), func(a Attempt) error {
		ev, err := ReplyEvent(3, 1, 7, a)
		if err != nil {
			return err
		}
		recorded = append(recorded, ev)
		requestsAtRecord = append(requestsAtRecord, answers.requests())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Answer == nil || out.Answer.Route.Provider != "p2" || out.Code != "" {
		t.Fatalf("outcome answer %+v, code %q; want p2's reply", out.Answer, out.Code)
	}
	if len(out.Attempts) != 2 || out.Attempts[0].Code != event.CodeProviderError {
		t.Fatalf("attempts %+v; want a provider error, then the reply", out.Attempts)
	}
	if !slices.Equal(requestsAtRecord, []int{0, 1}) {
		t.Errorf("the second model had %v requests when each attempt was recorded; want the cut attempt recorded before it was asked", requestsAtRecord)
	}

	failed, err := event.Decode[event.ModelReply](recorded[0].Body)
	if err != nil {
		t.Fatal(err)
	}
	if failed.Fault == nil || len(failed.Items) != 0 || recorded[0].Raw != nil || failed.Provider != "p1" || failed.Turn != 3 || failed.RequestSeq != 7 {
		t.Errorf("the cut attempt's record %+v, raw %d bytes; want its fault from p1 and no reply", failed, len(recorded[0].Raw))
	}
	reply, err := event.Decode[event.ModelReply](recorded[1].Body)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Fault != nil || reply.Model != "m2" || reply.ServedModel != "m2-served" || reply.API != string(agentloop.AnthropicMessages) ||
		reply.APIVersion != "2023-06-01" || out.Answer.ServedModel() != "m2-served" {
		t.Errorf("the reply's record %+v, served by %q; want p2's model m2 and API, served by m2-served", reply, out.Answer.ServedModel())
	}
	var call *event.Item
	for i := range reply.Items {
		if reply.Items[i].Type == event.ItemFunctionCall {
			call = &reply.Items[i]
		}
	}
	if call == nil || call.Name != "bash" || call.CallID != "toolu_1" {
		t.Fatalf("reply items %+v; want the bash call", reply.Items)
	}
	var args map[string]string
	if err := json.Unmarshal([]byte(call.Arguments), &args); err != nil || args["command"] != "ls" {
		t.Errorf("the call's arguments %q; want {\"command\":\"ls\"}", call.Arguments)
	}
	back, err := Messages(reply.Items)
	if err != nil {
		t.Fatal(err)
	}
	if len(back) != 1 || back[0].Role != agentloop.Assistant || !blocksEqual(back[0].Blocks, out.Answer.Result.Step.Blocks) {
		t.Errorf("the recorded items read back as %+v; want the reply's blocks %+v", back, out.Answer.Result.Step.Blocks)
	}

	ended := spans.Ended()
	if len(ended) != 2 {
		t.Fatalf("%d spans; want one per attempt", len(ended))
	}
	for i, span := range ended {
		attrs := map[attribute.Key]attribute.Value{}
		for _, kv := range span.Attributes() {
			attrs[kv.Key] = kv.Value
		}
		for key, want := range map[attribute.Key]string{
			"legion.session.id":      session.ID.String(),
			"legion.session.root_id": session.Root.String(),
			"legion.agent":           "worker",
			"legion.account":         routes[i].Account,
			"gen_ai.request.model":   routes[i].Model.ID,
		} {
			if got := attrs[key].AsString(); got != want {
				t.Errorf("span %d: %s = %q; want %q", i, key, got, want)
			}
		}
	}
	if ended[0].Status().Code != codes.Error || ended[1].Status().Code == codes.Error {
		t.Errorf("span statuses %v, %v; want the cut attempt's alone an error", ended[0].Status(), ended[1].Status())
	}
}

func blocksEqual(a, b []agentloop.Block) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := a[i], b[i]
		if x.Kind != y.Kind || x.Text != y.Text || x.ToolCallID != y.ToolCallID || x.Name != y.Name || x.Phase != y.Phase ||
			x.Signature != y.Signature || x.Redacted != y.Redacted || x.ItemID != y.ItemID || x.Encrypted != y.Encrypted {
			return false
		}
		if x.Kind == agentloop.ToolCallBlock {
			var xi, yi any
			if json.Unmarshal(x.Input, &xi) != nil || json.Unmarshal(y.Input, &yi) != nil || !jsonEqual(xi, yi) {
				return false
			}
		}
	}
	return true
}

func jsonEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// TestEachFailureEndsItsTurnWithItsCode runs each failure a provider gives through agentloop.Call:
// an overflow ends the call at once with context_overflow, in either of its two forms, and a
// refusal falls through to the next model.
func TestEachFailureEndsItsTurnWithItsCode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		first         *standIn
		want          event.TurnCode
		answered      bool
		secondAsked   bool
		cancelContext bool
	}{
		{name: "a 400 that names the context window", first: newStandIn(t, status(400, "invalid_request_error", "prompt is too long: 250000 tokens > 200000 maximum")),
			want: event.CodeContextOverflow},
		{name: "a reply cut by the context window", first: newStandIn(t, stopsWith("m1", "model_context_window_exceeded")),
			want: event.CodeContextOverflow},
		{name: "a refusal", first: newStandIn(t, stopsWith("m1", "refusal")),
			want: event.CodeModelRefused, answered: true, secondAsked: true},
		{name: "an error status the retry does not clear", first: newStandIn(t, status(529, "overloaded_error", "Overloaded")),
			want: event.CodeProviderError, answered: true, secondAsked: true},
		{name: "a cancelled context", first: newStandIn(t, textAndCall("m1")),
			want: event.CodeCancelled, cancelContext: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			second := newStandIn(t, textAndCall("m2"))
			_, routes := deployment(t, tc.first, second)
			ctx := t.Context()
			if tc.cancelContext {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			out, err := Client{}.Call(ctx, routes, 0, same(request()), nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := out.Attempts[0].Code; got != tc.want {
				t.Errorf("the first attempt's code %q (fault %q, status %d, %q, err %v); want %q", got,
					out.Attempts[0].Result.Fault, out.Attempts[0].Result.Status, out.Attempts[0].Result.Detail, out.Attempts[0].Err, tc.want)
			}
			if (out.Answer != nil) != tc.answered {
				t.Errorf("answered %v; want %v", out.Answer != nil, tc.answered)
			}
			if !tc.answered && out.Code != tc.want {
				t.Errorf("the turn's code %q; want %q", out.Code, tc.want)
			}
			if asked := second.requests() > 0; asked != tc.secondAsked {
				t.Errorf("the second model asked: %v; want %v", asked, tc.secondAsked)
			}
		})
	}
}

func TestOutputLimitKeepsPartialReplyWithoutFallback(t *testing.T) {
	first := newStandIn(t, stopsWith("m1-served", "max_tokens"))
	fallback := newStandIn(t, textAndCall("m2"))
	_, routes := deployment(t, first, fallback)
	var recorded []event.Event
	out, err := (Client{}).Call(t.Context(), routes, 0, same(request()), func(a Attempt) error {
		ev, err := ReplyEvent(1, 1, 2, a)
		recorded = append(recorded, ev)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Answer == nil || out.Answer.Code != "output_limit" || len(recorded) != 1 || fallback.requests() != 0 {
		t.Fatalf("answer %+v, %d events, %d fallback requests; want partial answer and no fallback", out.Answer, len(recorded), fallback.requests())
	}
	reply, err := event.Decode[event.ModelReply](recorded[0].Body)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Fault != nil || reply.ServedModel != "m1-served" || reply.Items[0].Content[0].Text != "No." ||
		len(recorded[0].Raw) == 0 {
		t.Fatalf("reply %+v, raw %s; want the partial text, serving model and raw output", reply, recorded[0].Raw)
	}
}

func TestProviderOverflowTriesTheLargerRoute(t *testing.T) {
	small := newStandIn(t, stopsWith("m1", "model_context_window_exceeded"))
	large := newStandIn(t, textAndCall("m2"))
	_, routes := deployment(t, small, large)
	routes[0].Entry.ContextWindow, routes[1].Entry.ContextWindow = 8_192, 32_768
	out, err := (Client{}).Call(t.Context(), routes, 100, same(request()), nil)
	if err != nil {
		t.Fatal(err)
	}
	if out.Answer == nil || out.Answer.Route.Model.ID != "m2" {
		t.Fatalf("outcome %+v; want an answer from the larger route", out)
	}
}

func TestModelCatalogBudgetsAnswerAndThinkingSeparately(t *testing.T) {
	first := newStandIn(t, cutMidReply("m1"))
	second := newStandIn(t, textAndCall("m2"))
	_, routes := deployment(t, first, second)
	routes[0].Entry.OutputTokens, routes[0].Entry.ThinkingTokens = 3_000, 4_000
	routes[1].Entry.OutputTokens, routes[1].Entry.ThinkingTokens = 2_000, 8_000
	routes[1].Model.Effort = "off"
	out, err := (Client{}).Call(t.Context(), routes, 0, same(request()), nil)
	if err != nil || out.Answer == nil || out.Answer.Route.Model.ID != "m2" {
		t.Fatalf("model fallback returned %+v, %v", out, err)
	}
	for i, s := range []*standIn{first, second} {
		var wire struct {
			MaxTokens int `json:"max_tokens"`
		}
		s.mu.Lock()
		body := s.bodies[0]
		s.mu.Unlock()
		want := []int{7_000, 2_000}[i]
		if err := json.Unmarshal(body, &wire); err != nil || wire.MaxTokens != want {
			t.Fatalf("route %d max_tokens=%d, want %d: %s (%v)", i, wire.MaxTokens, want, body, err)
		}
	}
}

func TestCompactionCanCapTheCombinedModelAllowance(t *testing.T) {
	provider := newStandIn(t, stopsWith("m1", "end_turn"))
	_, routes := deployment(t, provider)
	routes[0].Entry.OutputTokens, routes[0].Entry.ThinkingTokens = 3_000, 4_000
	req := request()
	req.MaxOutputTokens = 384
	out, err := (Client{}).Call(t.Context(), routes, 0, same(req), nil)
	if err != nil || out.Answer == nil {
		t.Fatalf("bounded summary returned %+v, %v", out, err)
	}
	var wire struct {
		MaxTokens int `json:"max_tokens"`
	}
	provider.mu.Lock()
	defer provider.mu.Unlock()
	if err := json.Unmarshal(provider.bodies[0], &wire); err != nil || wire.MaxTokens != 384 {
		t.Fatalf("combined summary max_tokens=%d, want 384 (%v)", wire.MaxTokens, err)
	}
}

func TestAdmissionEstimatesStructuralTokensWithoutRaisingTheProseRatio(t *testing.T) {
	estimate := func(s string) int {
		req := Request{Input: []agentloop.Message{{Role: agentloop.User,
			Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: s}}}}}
		return AdmissionTokens(req, agentloop.AnthropicMessages, agentdef.ModelEntry{})
	}
	prose := estimate(strings.Repeat("long word ", 100))
	code := estimate(strings.Repeat("{}[];{}[];", 100))
	if prose > 300 || code < 750 {
		t.Fatalf("equal-byte inputs estimated as prose=%d and code=%d; want the syntax-heavy input to cost more", prose, code)
	}
}

func TestReplyEventPreservesNativeItemBytes(t *testing.T) {
	const raw = `[{ "type": "message", "text": "\u0061" },{"literal": "<>"}]`
	a := Attempt{Result: agentloop.CallResult{Step: agentloop.Step{Native: []json.RawMessage{
		json.RawMessage(`{ "type": "message", "text": "\u0061" }`),
		json.RawMessage(`{"literal": "<>"}`),
	}}}}
	ev, err := ReplyEvent(1, 1, 2, a)
	if err != nil || string(ev.Raw) != raw {
		t.Fatalf("raw %s, %v; want %s", ev.Raw, err, raw)
	}
}

func TestModelCallSuppliesWireAndReplyByteBounds(t *testing.T) {
	s := newStandIn(t, textAndCall("m1"))
	_, routes := deployment(t, s)
	client := Client{Model: func(ctx context.Context, req agentloop.CallRequest) (agentloop.CallResult, error) {
		if req.ReplyLimit <= 0 || req.StreamLimit < int64(req.ReplyLimit) {
			t.Fatalf("wire limit %d, reply limit %d; want both bounded", req.StreamLimit, req.ReplyLimit)
		}
		return agentloop.Call(ctx, req)
	}}
	if out, err := client.Call(t.Context(), routes, 0, same(request()), nil); err != nil || out.Answer == nil {
		t.Fatalf("bounded request returned %+v, %v", out, err)
	}
}

func TestDollarBudgetSkipsAnUnpricedProviderRoute(t *testing.T) {
	for _, tc := range []struct {
		name   string
		caller Caller
	}{
		{name: "default"},
		{name: "injected", caller: agentloop.Call},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unpriced := newStandIn(t, textAndCall("unpriced"))
			priced := newStandIn(t, textAndCall("priced"))
			_, routes := deployment(t, unpriced, priced)
			routes[1].Model.Price = agentloop.Price{Input: 1, Output: 1}
			out, err := (Client{CostLimit: 1, Model: tc.caller}).Call(t.Context(), routes, 0, same(request()), nil)
			if err != nil || out.Answer == nil || out.Answer.ServedModel() != "priced" || unpriced.requests() != 0 {
				t.Fatalf("budgeted call returned %+v, %v after %d requests to an unpriced provider", out, err, unpriced.requests())
			}
		})
	}
}

func TestUnpricedRouteIsRefusedForCompactionOutsideATurn(t *testing.T) {
	unpriced := newStandIn(t, textAndCall("unpriced"))
	_, routes := deployment(t, unpriced)
	out, err := (Client{RequirePrice: true}).Call(t.Context(), routes, 0, same(request()), nil)
	if err != nil || out.Answer != nil || len(out.Attempts) != 1 || unpriced.requests() != 0 {
		t.Fatalf("unpriced compaction returned %+v, %v after %d requests; want one refusal without any request", out, err, unpriced.requests())
	}
	if refused := out.Attempts[0]; refused.Err == nil || !strings.Contains(refused.Err.Error(), "no input or output price") {
		t.Fatalf("attempt = %+v; want the missing-price reason", refused)
	}
}

// TestARecordThatFailsEndsTheCall stops at a record the log refused, as a driver that lost its
// lease must call no further model.
func TestARecordThatFailsEndsTheCall(t *testing.T) {
	t.Parallel()
	second := newStandIn(t, textAndCall("m2"))
	_, routes := deployment(t, newStandIn(t, status(529, "overloaded_error", "Overloaded")), second)
	fenced := errors.New("fenced")
	_, err := Client{}.Call(t.Context(), routes, 0, same(request()), func(Attempt) error { return fenced })
	if !errors.Is(err, fenced) {
		t.Errorf("Call = %v; want the record's error", err)
	}
	if second.requests() != 0 {
		t.Errorf("the second model got %d requests after the record failed; want none", second.requests())
	}
}

// TestARouteWhoseWindowCannotHoldTheRequestIsSkipped calls routes whose deployment entries name a
// context window: a route whose window is smaller than the request's input tokens is recorded as
// a context_overflow attempt and sent nothing, and the call goes on to the next route; a request
// that fits, or whose size is unknown (0), is sent.
func TestARouteWhoseWindowCannotHoldTheRequestIsSkipped(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		windows       []int
		first         func(http.ResponseWriter)
		inputTokens   int
		answeredBy    string
		code          event.TurnCode
		skipped       int
		smallRequests int
	}{
		{"big fails, small is too small", []int{4000, 400}, status(529, "overloaded_error", "Overloaded"), 1000, "", event.CodeProviderError, 1, 0},
		{"big fails, small holds it", []int{4000, 400}, status(529, "overloaded_error", "Overloaded"), 300, "p2", "", 0, 1},
		{"big fails, the size is unknown", []int{4000, 400}, status(529, "overloaded_error", "Overloaded"), 0, "p2", "", 0, 1},
		{"small first is skipped, big answers", []int{400, 4000}, textAndCall("never"), 1000, "p2", "", 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			first := newStandIn(t, tc.first)
			second := newStandIn(t, textAndCall("m2"))
			_, routes := deployment(t, first, second)
			for i, w := range tc.windows {
				routes[i].Entry.ContextWindow = w
			}
			small := first
			if tc.windows[1] < tc.windows[0] {
				small = second
			}
			var recorded []Attempt
			out, err := Client{}.Call(t.Context(), routes, tc.inputTokens, same(request()), func(a Attempt) error {
				recorded = append(recorded, a)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			answeredBy := ""
			if out.Answer != nil {
				answeredBy = out.Answer.Route.Provider
			}
			skipped := 0
			for _, a := range recorded {
				if errors.Is(a.Err, ErrContextWindow) {
					skipped++
					if a.Code != event.CodeContextOverflow {
						t.Errorf("a skipped route's code %q; want context_overflow", a.Code)
					}
				}
			}
			if answeredBy != tc.answeredBy || out.Code != tc.code || skipped != tc.skipped || small.requests() != tc.smallRequests ||
				len(recorded) != len(out.Attempts) {
				t.Errorf("answered by %q, code %q, %d skipped, the small model asked %d times, %d of %d attempts recorded; want %q, %q, %d, %d, all",
					answeredBy, out.Code, skipped, small.requests(), len(recorded), len(out.Attempts), tc.answeredBy, tc.code, tc.skipped, tc.smallRequests)
			}
		})
	}
}

func TestVisionFallbackKeepsTheMeasuredSizeFloor(t *testing.T) {
	t.Parallel()
	primary := newStandIn(t, status(529, "overloaded_error", "Overloaded"))
	small := newStandIn(t, status(400, "invalid_request_error", "prompt is too long"))
	large := newStandIn(t, textAndCall("large served"))
	_, routes := deployment(t, primary, small, large)
	for i, window := range []int{2000, 800, 4000} {
		routes[i].Entry = agentdef.ModelEntry{ContextWindow: window, Vision: true}
	}
	req := request()
	req.Input[0].Blocks = append(req.Input[0].Blocks, agentloop.Block{
		Kind: agentloop.ImageBlock, MediaType: "image/gif", Data: "R0lGODlhAQABAIAAAAAAAP///ywAAAAAAQABAAACAUwAOw==",
	})
	out, err := Client{}.Call(t.Context(), routes, 1000, same(req), nil)
	if err != nil || out.Answer == nil || out.Answer.Route.Provider != "p3" || small.requests() != 0 {
		t.Fatalf("answer %+v (%v), small route got %d requests; want p3 without calling p2", out.Answer, err, small.requests())
	}
}

func same(req Request) func(Route) (Request, error) {
	return func(Route) (Request, error) { return req, nil }
}

// TestEachRouteGetsItsOwnRequest falls back from m1 to m2 of the same API kind with a window that
// holds m1's signed thinking: the request m2 is sent holds none of it.
func TestEachRouteGetsItsOwnRequest(t *testing.T) {
	t.Parallel()
	first := newStandIn(t, status(529, "overloaded_error", "Overloaded"))
	second := newStandIn(t, textAndCall("m2"))
	_, routes := deployment(t, first, second)
	build := func(r Route) (Request, error) {
		req := request()
		earlier := agentloop.Message{Role: agentloop.Assistant, Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: "Earlier."}}}
		if r.Model.ID == "m1" {
			earlier.Blocks = append([]agentloop.Block{{Kind: agentloop.ThinkingBlock, Text: "m1 thought", Signature: "m1-signature"}}, earlier.Blocks...)
		}
		req.History = []agentloop.Message{req.Input[0], earlier}
		req.Input = []agentloop.Message{{Role: agentloop.User, Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: "Go on."}}}}
		return req, nil
	}
	out, err := Client{}.Call(t.Context(), routes, 0, build, nil)
	if err != nil || out.Answer == nil || out.Answer.Route.Model.ID != "m2" {
		t.Fatalf("Call = %+v, %v; want m2's reply", out, err)
	}
	first.mu.Lock()
	defer first.mu.Unlock()
	second.mu.Lock()
	defer second.mu.Unlock()
	if !strings.Contains(string(first.bodies[0]), "m1-signature") {
		t.Errorf("m1's request holds no m1 signature: %s", first.bodies[0])
	}
	for _, body := range second.bodies {
		if strings.Contains(string(body), "m1-signature") {
			t.Errorf("m2's request holds m1's signed thinking: %s", body)
		}
	}
}

// TestCallSkipsUnrenderableRoute limits a call to two of its three tools over a route whose model
// has neither tool-change feature, then one whose deployment entry says it takes tool changes: the
// first attempt fails with the refusal's text before its model gets any request, and the second
// answers with the limit sent as a system message. On the first route alone the turn ends
// provider_error with that text.
func TestCallSkipsUnrenderableRoute(t *testing.T) {
	t.Parallel()
	req := request()
	for _, name := range []string{"read", "write"} {
		req.Tools = append(req.Tools, agentloop.ToolSpec{Name: name, Description: "Touches a file.",
			Schema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`)})
	}
	req.ToolChanges = []agentloop.ToolChange{{After: 0, Allowed: []string{"read", "write"}}}
	const refusal = "model m1 (anthropic-messages) has neither mid-conversation tool changes nor allowed tools, so it cannot limit its tools to [read write] without changing the tools array"

	plain, takes := newStandIn(t, textAndCall("m1")), newStandIn(t, textAndCall("m2"))
	d, _ := deployment(t, plain, takes)
	p := d.Providers["p2"]
	p.Models = map[string]agentdef.ModelEntry{"m2": {ToolChanges: true}}
	d.Providers["p2"] = p
	routes, err := Routes(d, agentdef.Definition{Name: "worker", Models: []string{"p1/m1", "p2/m2"}})
	if err != nil {
		t.Fatal(err)
	}
	var recorded []event.Event
	out, err := Client{}.Call(t.Context(), routes, 0, same(req), func(a Attempt) error {
		ev, err := ReplyEvent(1, 1, 1, a)
		recorded = append(recorded, ev)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Answer == nil || out.Answer.Route.Model.ID != "m2" || len(out.Attempts) != 2 {
		t.Fatalf("outcome %+v; want m2's reply after one failed attempt", out)
	}
	first := out.Attempts[0]
	if first.Code != event.CodeProviderError || !errors.Is(first.Err, agentloop.ErrToolChangeUnsupported) || first.Err.Error() != refusal {
		t.Errorf("the first attempt's code %q, error %v; want provider_error and %q", first.Code, first.Err, refusal)
	}
	if failed, err := event.Decode[event.ModelReply](recorded[0].Body); err != nil || failed.Fault == nil || failed.Fault.Detail != refusal {
		t.Errorf("the first attempt's record %+v, %v; want its fault to say %q", failed, err, refusal)
	}
	if n := plain.requests(); n != 0 {
		t.Errorf("m1 got %d requests; want none", n)
	}
	takes.mu.Lock()
	body := takes.bodies[0]
	takes.mu.Unlock()
	var sent struct {
		Messages []struct {
			Role    string `json:"role"`
			Content []struct {
				Type string `json:"type"`
				Tool struct {
					Name string `json:"name"`
				} `json:"tool"`
			} `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &sent); err != nil || len(sent.Messages) != 2 || sent.Messages[1].Role != "system" ||
		len(sent.Messages[1].Content) != 1 || sent.Messages[1].Content[0].Type != "tool_removal" || sent.Messages[1].Content[0].Tool.Name != "bash" {
		t.Errorf("m2's request does not withdraw bash in a system message after the question (%v): %s", err, body)
	}

	out, err = Client{}.Call(t.Context(), routes[:1], 0, same(req), nil)
	if err != nil {
		t.Fatal(err)
	}
	if out.Answer != nil || out.Code != event.CodeProviderError || len(out.Attempts) != 1 || out.Attempts[0].Err == nil || out.Attempts[0].Err.Error() != refusal {
		t.Errorf("outcome on m1 alone %+v; want the turn to end provider_error with %q", out, refusal)
	}
	if n := plain.requests(); n != 0 {
		t.Errorf("m1 got %d requests; want none", n)
	}
}

func TestGuardRefusalDoesNotFallBackAndKeepsAttemptUsage(t *testing.T) {
	t.Parallel()
	refused := errors.New("stop committed")
	var checks, sends, records int
	model := func(ctx context.Context, req agentloop.CallRequest) (agentloop.CallResult, error) {
		if err := req.BeforeAttempt(ctx); err != nil {
			return agentloop.CallResult{}, &agentloop.AttemptGuardError{Err: err}
		}
		sends++
		if err := req.BeforeAttempt(ctx); err != nil {
			return agentloop.CallResult{Step: agentloop.Step{Usage: agentloop.Usage{Input: 12, CostUSD: 0.25, Metered: true, Estimated: true}}}, &agentloop.AttemptGuardError{Err: err}
		}
		return agentloop.CallResult{}, nil
	}
	client := Client{Model: model, BeforeAttempt: func(context.Context) error {
		checks++
		if checks > 1 {
			return refused
		}
		return nil
	}}
	routes := []Route{{Route: agentdef.Route{Provider: "one", Model: "m1"}}, {Route: agentdef.Route{Provider: "two", Model: "m2"}}}
	out, err := client.Call(t.Context(), routes, 0, same(request()), func(Attempt) error { records++; return nil })
	if !errors.Is(err, refused) || sends != 1 || checks != 2 || records != 0 || len(out.Attempts) != 1 {
		t.Fatalf("Call = %+v, %v; sends %d checks %d records %d", out, err, sends, checks, records)
	}
	usage := out.Attempts[0].Result.AttemptUsage()
	if usage.Input != 12 || usage.CostUSD != 0.25 || !usage.Metered || !usage.Estimated {
		t.Fatalf("discarded attempt usage %+v; want first send charged exactly once", usage)
	}
}

func TestGuardRefusalStopsFallbackBeforeItsSend(t *testing.T) {
	t.Parallel()
	refused := errors.New("stop committed")
	var checks, sends, records int
	client := Client{
		BeforeAttempt: func(context.Context) error {
			checks++
			if checks > 1 {
				return refused
			}
			return nil
		},
		Model: func(ctx context.Context, req agentloop.CallRequest) (agentloop.CallResult, error) {
			if err := req.BeforeAttempt(ctx); err != nil {
				return agentloop.CallResult{}, &agentloop.AttemptGuardError{Err: err}
			}
			sends++
			return agentloop.CallResult{Fault: agentloop.FaultProviderError}, nil
		},
	}
	routes := []Route{{Route: agentdef.Route{Provider: "one", Model: "m1"}}, {Route: agentdef.Route{Provider: "two", Model: "m2"}}}
	out, err := client.Call(t.Context(), routes, 0, same(request()), func(Attempt) error { records++; return nil })
	if !errors.Is(err, refused) || sends != 1 || checks != 2 || records != 1 || len(out.Attempts) != 2 {
		t.Fatalf("Call = %+v, %v; sends %d checks %d records %d", out, err, sends, checks, records)
	}
	if out.Attempts[0].ID == "" || out.Attempts[1].ID == "" || out.Attempts[0].ID == out.Attempts[1].ID {
		t.Fatalf("fallback attempts do not have distinct identities: %+v", out.Attempts)
	}
	reply, err := ReplyEvent(1, 1, 1, out.Attempts[0])
	if err != nil {
		t.Fatal(err)
	}
	body, err := event.Decode[event.ModelReply](reply.Body)
	if err != nil || body.AttemptID != out.Attempts[0].ID {
		t.Fatalf("reply identity %q, %v; want %q", body.AttemptID, err, out.Attempts[0].ID)
	}
	if usage := out.Attempts[1].Result.AttemptUsage(); usage != (agentloop.Usage{}) {
		t.Fatalf("the blocked fallback charged %+v", usage)
	}
}
