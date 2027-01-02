package agentloop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

func TestOpenAIChatSendsTheEndpointsQueryAndTheBearerToken(t *testing.T) {
	t.Parallel()
	s := newStandIn(t, chatStream("stop", chatUsage{Prompt: 120, Cached: 20, Completion: 30, Reasoning: 5}, "The note ", "says plum."))
	f := newFixture(t, s, OpenAIChat, 1)
	f.req.Model.Endpoint.Query = url.Values{"api-version": {"2024-10-21"}}
	writeToken(t, f.token, "the-chat-token")
	result, err := Run(context.Background(), f.req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Fault != "" || result.Text != "The note says plum." {
		t.Fatalf("result %+v, want the answer and no fault", result)
	}
	got := s.requests()
	if len(got) != 1 {
		t.Fatalf("%d model calls, want 1", len(got))
	}
	if got[0].path != "/chat/completions" {
		t.Errorf("the call went to %s, want /chat/completions", got[0].path)
	}
	query, err := url.ParseQuery(got[0].query)
	if err != nil {
		t.Fatalf("the call's query %q: %v", got[0].query, err)
	}
	if want := []string{"2024-10-21"}; !reflect.DeepEqual(query["api-version"], want) {
		t.Errorf("the call's api-version %v, want the endpoint's %v", query["api-version"], want)
	}
	if auth := got[0].header.Get("Authorization"); auth != "Bearer the-chat-token" {
		t.Errorf("Authorization %q, want the request's token as a bearer token", auth)
	}
	want := Usage{
		Input: 100, Output: 30, CacheRead: 20, Reasoning: 5,
		CostUSD: (100*anthropicPrice.Input + 30*anthropicPrice.Output + 20*anthropicPrice.CacheRead) / 1e6,
		Metered: true,
	}
	if got := result.Usage; got.Input != want.Input || got.Output != want.Output ||
		got.CacheRead != want.CacheRead || got.Reasoning != want.Reasoning || !got.Metered ||
		math.Abs(got.CostUSD-want.CostUSD) > 1e-12 {
		t.Errorf("usage %+v, want the stream's usage chunk metered as %+v", got, want)
	}
}

func TestOpenAIChatCountsReasoningTheProviderReportsApart(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name              string
		usage             string
		output, reasoning int
	}{
		{
			name:   "reasoning counted apart from the completion tokens",
			usage:  `{"prompt_tokens":120,"completion_tokens":222,"total_tokens":1326,"completion_tokens_details":{"reasoning_tokens":984}}`,
			output: 222 + 984, reasoning: 984,
		},
		{
			name:   "reasoning counted among the completion tokens, OpenAI's convention",
			usage:  `{"prompt_tokens":120,"completion_tokens":222,"total_tokens":342,"completion_tokens_details":{"reasoning_tokens":184}}`,
			output: 222, reasoning: 184,
		},
		{
			name:   "a usage with no total",
			usage:  `{"prompt_tokens":120,"completion_tokens":222,"completion_tokens_details":{"reasoning_tokens":984}}`,
			output: 222, reasoning: 984,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newStandIn(t, chatStreamOf("stop", json.RawMessage(c.usage), "The note says plum."))
			result, err := Run(context.Background(), newFixture(t, s, OpenAIChat, 1).req)
			if err != nil || result.Fault != "" || len(result.Steps) != 1 {
				t.Fatalf("result %+v, %v; want one answered call", result, err)
			}
			cost := (120*anthropicPrice.Input + float64(c.output)*anthropicPrice.Output) / 1e6
			for name, got := range map[string]Usage{"the step's": result.Steps[0].Usage, "the run's": result.Usage} {
				if got.Input != 120 || got.Output != c.output || got.Reasoning != c.reasoning || math.Abs(got.CostUSD-cost) > 1e-12 {
					t.Errorf("%s usage is %+v, want 120 input, %d output with %d of it reasoning, costing %v",
						name, got, c.output, c.reasoning, cost)
				}
			}
		})
	}
}

func TestOpenAIChatWithNoQuerySendsNoQueryString(t *testing.T) {
	t.Parallel()
	s := newStandIn(t, chatStream("stop", chatUsage{Prompt: 2, Completion: 3}, "The note says plum."))
	f := newFixture(t, s, OpenAIChat, 1)
	f.req.Model.Endpoint.Query = nil
	if result, err := Run(context.Background(), f.req); err != nil || result.Fault != "" {
		t.Fatalf("result %+v, %v", result, err)
	}
	got := s.requests()
	if len(got) != 1 {
		t.Fatalf("%d model calls, want 1", len(got))
	}
	if got[0].query != "" {
		t.Errorf("the call's query string is %q, want none", got[0].query)
	}
}

func TestAStepCarriesTheModelTheProviderServed(t *testing.T) {
	t.Parallel()
	s := newStandIn(t, chatStream("stop", chatUsage{Prompt: 2, Completion: 3}, "The note says plum."))
	f := newFixture(t, s, OpenAIChat, 1)
	result, err := Run(context.Background(), f.req)
	if err != nil || result.Fault != "" {
		t.Fatalf("result %+v, %v", result, err)
	}
	if len(result.Steps) != 1 {
		t.Fatalf("%d steps, want 1", len(result.Steps))
	}
	if got := result.Steps[0].Model; got != "gpt-standin" || got == f.req.Model.ID {
		t.Errorf("the step's model is %q, want the served gpt-standin and not the requested %q", got, f.req.Model.ID)
	}
}

func TestAStepCarriesTheModelTheGatewayServed(t *testing.T) {
	t.Parallel()
	stream, err := os.ReadFile(filepath.Join("testdata", "gateway-claude-opus-5-5-messages.sse"))
	if err != nil {
		t.Fatal(err)
	}
	s := newStandIn(t, reply{body: stream})
	f := newFixture(t, s, AnthropicMessages, 1)
	result, err := Run(context.Background(), f.req)
	if err != nil || result.Fault != "" {
		t.Fatalf("result %+v, %v", result, err)
	}
	if result.Text != "OK" || len(result.Steps) != 1 {
		t.Fatalf("the run answered %q in %d steps, want the gateway's OK in 1", result.Text, len(result.Steps))
	}
	if got := result.Steps[0].Model; got != "claude-opus-5-5" {
		t.Errorf("the step's model is %q, want claude-opus-5-5, which the gateway's answer names, and not the requested %q", got, f.req.Model.ID)
	}
}

func TestAUsageSaysWhetherTheProviderReportedReasoning(t *testing.T) {
	t.Parallel()
	gateway, err := os.ReadFile(filepath.Join("testdata", "gateway-claude-opus-5-5-messages.sse"))
	if err != nil {
		t.Fatal(err)
	}
	detailed := chatStream("stop", chatUsage{Prompt: 10, Completion: 3}, "OK")
	bare := detailed
	bare.body = bytes.ReplaceAll(detailed.body, []byte(`"completion_tokens_details":{"reasoning_tokens":0},`), nil)
	if bytes.Equal(bare.body, detailed.body) {
		t.Fatalf("the stand-in's Chat Completions usage holds no completion_tokens_details to take out: %s", detailed.body)
	}
	for _, c := range []struct {
		name     string
		kind     Kind
		reply    reply
		reported bool
	}{
		{"the gateway's Messages answer", AnthropicMessages, reply{body: gateway}, true},
		{"Anthropic's own Messages usage", AnthropicMessages, anthropicStream("end_turn", anthropicUsage{Input: 10, Output: 3}, anthropicText("OK")), false},
		{"a Chat Completions usage with its details", OpenAIChat, detailed, true},
		{"a Chat Completions usage without them", OpenAIChat, bare, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, newStandIn(t, c.reply), c.kind, 1)
			result, err := Run(context.Background(), f.req)
			if err != nil || result.Fault != "" {
				t.Fatalf("result %+v, %v", result, err)
			}
			if got := result.Usage; got.ReasoningReported != c.reported || got.Reasoning != 0 || !got.Metered {
				t.Errorf("usage %+v, want metered, 0 reasoning, reasoning reported %t", got, c.reported)
			}
			if got := result.Steps[0].Usage.ReasoningReported; got != c.reported {
				t.Errorf("the step's usage reports reasoning %t, want %t", got, c.reported)
			}
		})
	}
}

func TestOpenAIChatSendsEffortOffAsNone(t *testing.T) {
	t.Parallel()
	s := newStandIn(t, chatStream("stop", chatUsage{Prompt: 2, Completion: 3}, "The note says plum."))
	f := newFixture(t, s, OpenAIChat, 1)
	f.req.Model.Effort = "off"
	if result, err := Run(context.Background(), f.req); err != nil || result.Fault != "" {
		t.Fatalf("result %+v, %v", result, err)
	}
	got := s.requests()
	if len(got) != 1 {
		t.Fatalf("%d model calls, want 1", len(got))
	}
	if effort := got[0].decoded(t)["reasoning_effort"]; effort != "none" {
		t.Errorf("the call's reasoning_effort is %v, want none, the API's word for no reasoning", effort)
	}
}

func TestARunNamesItsSessionToTheGateway(t *testing.T) {
	t.Parallel()
	for _, session := range []string{"dispatch-model-aid-1f2e", ""} {
		s := newStandIn(t, anthropicStream("end_turn", anthropicUsage{Input: 10, Output: 5}, anthropicText("The note says plum.")))
		f := newFixture(t, s, AnthropicMessages, 1)
		f.req.Session = session
		if result, err := Run(context.Background(), f.req); err != nil || result.Fault != "" {
			t.Fatalf("result %+v, %v", result, err)
		}
		got := s.requests()
		if len(got) != 1 {
			t.Fatalf("%d model calls, want 1", len(got))
		}
		if header := got[0].header.Get("X-Litellm-Session-Id"); header != session {
			t.Errorf("a run naming the session %q sent the x-litellm-session-id header %q", session, header)
		}
	}
}

func TestAnthropicSendsEffortOffAsThinkingDisabledAtEffortLow(t *testing.T) {
	t.Parallel()
	for _, kind := range []Kind{AnthropicMessages, AzureAnthropic} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			s := newStandIn(t, anthropicStream("end_turn", anthropicUsage{Input: 2, Output: 3}, anthropicText("The note says plum.")))
			f := newFixture(t, s, kind, 1)
			f.req.Model.Effort = "off"
			if result, err := Run(context.Background(), f.req); err != nil || result.Fault != "" {
				t.Fatalf("result %+v, %v", result, err)
			}
			got := s.requests()
			if len(got) != 1 {
				t.Fatalf("%d model calls, want 1", len(got))
			}
			body := got[0].decoded(t)
			if thinking, _ := body["thinking"].(map[string]any); thinking["type"] != "disabled" {
				t.Errorf("the call's thinking is %v, want disabled", body["thinking"])
			}
			if config, _ := body["output_config"].(map[string]any); config["effort"] != "low" {
				t.Errorf("the call's output_config is %v, want effort low beside the disabled thinking", body["output_config"])
			}
		})
	}
}

func TestEffortThinkingOffDisablesThinkingAndSendsNoEffort(t *testing.T) {
	t.Parallel()
	for _, kind := range []Kind{AnthropicMessages, AzureAnthropic} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			s := newStandIn(t, anthropicStream("end_turn", anthropicUsage{Input: 2, Output: 3}, anthropicText("The note says plum.")))
			f := newFixture(t, s, kind, 1)
			f.req.Model.Effort = EffortThinkingOff
			if result, err := Run(context.Background(), f.req); err != nil || result.Fault != "" {
				t.Fatalf("result %+v, %v", result, err)
			}
			got := s.requests()
			if len(got) != 1 {
				t.Fatalf("%d model calls, want 1", len(got))
			}
			body := got[0].decoded(t)
			if thinking, _ := body["thinking"].(map[string]any); thinking["type"] != "disabled" {
				t.Errorf("the call's thinking is %v, want disabled", body["thinking"])
			}
			if config, _ := body["output_config"].(map[string]any); config != nil {
				if effort, sent := config["effort"]; sent {
					t.Errorf("the call's output_config carries effort %v, want no effort", effort)
				}
			}
		})
	}
	t.Run(string(OpenAIChat), func(t *testing.T) {
		t.Parallel()
		s := newStandIn(t, chatStream("stop", chatUsage{Prompt: 2, Completion: 3}, "The note says plum."))
		f := newFixture(t, s, OpenAIChat, 1)
		f.req.Model.Effort = EffortThinkingOff
		if result, err := Run(context.Background(), f.req); err != nil || result.Fault != "" {
			t.Fatalf("result %+v, %v", result, err)
		}
		if effort := s.requests()[0].decoded(t)["reasoning_effort"]; effort != "none" {
			t.Errorf("the call's reasoning_effort is %v, want none", effort)
		}
	})
}

func TestEffortUnsetSendsNeitherEffortNorThinking(t *testing.T) {
	t.Parallel()
	const answer = "The note says plum."
	anthropic := anthropicStream("end_turn", anthropicUsage{Input: 2, Output: 3}, anthropicText(answer))
	for _, c := range []struct {
		kind  Kind
		reply reply
	}{
		{AnthropicMessages, anthropic},
		{AzureAnthropic, anthropic},
		{OpenAIChat, chatStream("stop", chatUsage{Prompt: 2, Completion: 3}, answer)},
	} {
		t.Run(string(c.kind), func(t *testing.T) {
			t.Parallel()
			s := newStandIn(t, c.reply)
			f := newFixture(t, s, c.kind, 1)
			f.req.Model.Effort = EffortUnset
			if result, err := Run(context.Background(), f.req); err != nil || result.Fault != "" {
				t.Fatalf("result %+v, %v", result, err)
			}
			got := s.requests()
			if len(got) != 1 {
				t.Fatalf("%d model calls, want 1", len(got))
			}
			body := got[0].decoded(t)
			for _, field := range []string{"thinking", "output_config", "reasoning_effort"} {
				if value, sent := body[field]; sent {
					t.Errorf("the call's %s is %v, want no such field", field, value)
				}
			}
		})
	}
}

func TestOpenAIChatSendsTheFinalSchemaAsAJSONSchemaResponseFormat(t *testing.T) {
	t.Parallel()
	s := newStandIn(t, chatStream("stop", chatUsage{Prompt: 2, Completion: 3}, finalAnswer))
	f := newFixture(t, s, OpenAIChat, 1)
	f.req.Final = json.RawMessage(finalSchema)
	result, err := Run(context.Background(), f.req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Fault != "" || !sameJSON(t, result.Value, []byte(finalAnswer)) {
		t.Fatalf("result %+v, want %s and no fault", result, finalAnswer)
	}
	got := s.requests()
	if len(got) != 1 {
		t.Fatalf("%d model calls, want 1", len(got))
	}
	var body struct {
		Format *struct {
			Type   string `json:"type"`
			Schema *struct {
				Schema json.RawMessage `json:"schema"`
				Strict bool            `json:"strict"`
			} `json:"json_schema"`
		} `json:"response_format"`
	}
	if err := json.Unmarshal(got[0].body, &body); err != nil {
		t.Fatalf("the request body is no JSON object: %v\n%s", err, got[0].body)
	}
	if body.Format == nil || body.Format.Type != "json_schema" || body.Format.Schema == nil {
		t.Fatalf("the call's response_format is %s, want one of type json_schema carrying the request's schema",
			responseFormatOf(t, got[0]))
	}
	if !sameJSON(t, body.Format.Schema.Schema, []byte(finalSchema)) {
		t.Errorf("the call's response_format schema is %s, want the request's %s", body.Format.Schema.Schema, finalSchema)
	}
	if !body.Format.Schema.Strict {
		t.Errorf("the call's response_format is %s, want strict true: the schema binds the reply as it is generated",
			responseFormatOf(t, got[0]))
	}

	plain := newStandIn(t, chatStream("stop", chatUsage{Prompt: 2, Completion: 3}, "The note says plum."))
	g := newFixture(t, plain, OpenAIChat, 1)
	if result, err := Run(context.Background(), g.req); err != nil || result.Fault != "" {
		t.Fatalf("the run with no Final: %+v, %v", result, err)
	}
	free := plain.requests()
	if len(free) != 1 {
		t.Fatalf("%d model calls with no Final, want 1", len(free))
	}
	if format, ok := free[0].decoded(t)["response_format"]; ok {
		t.Errorf("the call with no Final sends response_format %v, want none", format)
	}
}

func responseFormatOf(t *testing.T, r recorded) []byte {
	t.Helper()
	format, err := json.Marshal(r.decoded(t)["response_format"])
	if err != nil {
		t.Fatal(err)
	}
	return format
}

func TestAzureAnthropicSendsTheDeploymentNameAndTheBearerToken(t *testing.T) {
	t.Parallel()
	answered := func() reply {
		return anthropicStream("end_turn", anthropicUsage{Input: 1, Output: 1}, anthropicText("The note says plum."))
	}
	s := newStandIn(t, answered())
	f := newFixture(t, s, AzureAnthropic, 1)
	f.req.Model.Endpoint.Deployment = "claude-standin-deployment"
	writeToken(t, f.token, "the-azure-token")
	result, err := Run(context.Background(), f.req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Fault != "" || result.Text != "The note says plum." {
		t.Fatalf("result %+v, want the answer and no fault", result)
	}
	got := s.requests()
	if len(got) != 1 {
		t.Fatalf("%d model calls, want 1", len(got))
	}
	if got[0].path != "/anthropic/v1/messages" {
		t.Errorf("the call went to %s, want the Messages path under /anthropic", got[0].path)
	}
	if auth := got[0].header.Get("Authorization"); auth != "Bearer the-azure-token" {
		t.Errorf("Authorization %q, want the request's token as a bearer token", auth)
	}
	if key := got[0].header.Get("X-Api-Key"); key != "" {
		t.Errorf("the call carries X-Api-Key %q, want none: the token goes in the bearer header", key)
	}
	if model := got[0].decoded(t)["model"]; model != "claude-standin-deployment" {
		t.Errorf("the call names the model %v, want the endpoint's deployment", model)
	}

	bare := newStandIn(t, answered())
	g := newFixture(t, bare, AzureAnthropic, 1)
	if result, err := Run(context.Background(), g.req); err != nil || result.Fault != "" {
		t.Fatalf("the run with no deployment: %+v, %v", result, err)
	}
	if model := bare.requests()[0].decoded(t)["model"]; model != g.req.Model.ID {
		t.Errorf("with no deployment the call names the model %v, want the model's own id %s", model, g.req.Model.ID)
	}
}

func TestAzureAnthropicMarksTheCacheLikeAnthropic(t *testing.T) {
	t.Parallel()
	s := newStandIn(t,
		anthropicStream("tool_use", anthropicUsage{Input: 10, Output: 5}, anthropicToolUse("toolu_1", toolName, map[string]any{"path": "note.txt"})),
		anthropicStream("end_turn", anthropicUsage{Input: 20, Output: 9}, anthropicText("The note says plum.")),
	)
	f := newFixture(t, s, AzureAnthropic, 2)
	f.req.History = anthropicHistory()
	if result, err := Run(context.Background(), f.req); err != nil || result.Fault != "" {
		t.Fatalf("result %+v, %v", result, err)
	}
	got := s.requests()
	if len(got) != 2 {
		t.Fatalf("%d model calls, want 2", len(got))
	}
	wantMarks := [][]int{{1, 2}, {1, 4}}
	for i, r := range got {
		if n := countKey(r.decoded(t), "cache_control"); n != 2 {
			t.Errorf("call %d carries %d cache marks, want 2", i+1, n)
		}
		if marks := marked(t, r); !reflect.DeepEqual(marks, wantMarks[i]) {
			t.Errorf("call %d marks messages %v, want %v (the history's end and the newest message)", i+1, marks, wantMarks[i])
		}
	}
}

const proseSchema = `{"type":"object","properties":{"prose":{"type":"string"}},"required":["prose"],"additionalProperties":false}`

var proseDeltas = []string{`{"prose":"The note `, `says plum`, ` and pear."}`}

func sameJSON(t *testing.T, a, b []byte) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal(a, &x); err != nil {
		t.Fatalf("%.200q is no JSON: %v", a, err)
	}
	if err := json.Unmarshal(b, &y); err != nil {
		t.Fatalf("%.200q is no JSON: %v", b, err)
	}
	return reflect.DeepEqual(x, y)
}

func TestOnTextOnPartialAndOnStepSeeTheRunAsItHappens(t *testing.T) {
	t.Parallel()
	s := newStandIn(t,
		anthropicStream("tool_use", anthropicUsage{Input: 10, Output: 5}, anthropicToolUse("toolu_1", toolName, map[string]any{"path": "note.txt"})),
		anthropicStream("end_turn", anthropicUsage{Input: 20, Output: 9}, anthropicTexts(proseDeltas...)),
	)
	f := newFixture(t, s, AnthropicMessages, 2)
	f.req.Final = json.RawMessage(proseSchema)
	var mu sync.Mutex
	var texts, partials []string
	var steps []Step
	f.req.OnText = func(delta string) error {
		mu.Lock()
		defer mu.Unlock()
		texts = append(texts, delta)
		return nil
	}
	f.req.OnPartial = func(_ int, snapshot json.RawMessage) error {
		mu.Lock()
		defer mu.Unlock()
		partials = append(partials, string(snapshot))
		return nil
	}
	f.req.OnStep = func(step Step) error {
		mu.Lock()
		defer mu.Unlock()
		steps = append(steps, step)
		return nil
	}
	result, err := Run(context.Background(), f.req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Fault != "" {
		t.Fatalf("result %+v, want no fault: %s", result, result.Detail)
	}

	if len(texts) < 2 {
		t.Errorf("OnText saw %v, want the reply as several deltas", texts)
	}
	if joined := strings.Join(texts, ""); joined != result.Text {
		t.Errorf("OnText's deltas join to %q, want the reply %q", joined, result.Text)
	}
	if len(partials) < 2 {
		t.Fatalf("OnPartial saw %d snapshots, want at least 2", len(partials))
	}
	for i, snapshot := range partials {
		if !json.Valid([]byte(snapshot)) {
			t.Errorf("snapshot %d is no JSON: %q", i+1, snapshot)
		}
	}
	if last := partials[len(partials)-1]; !sameJSON(t, []byte(last), result.Value) {
		t.Errorf("the last snapshot is %s, want the run's value %s", last, result.Value)
	}
	if first := partials[0]; !strings.Contains(first, "The note") || sameJSON(t, []byte(first), result.Value) {
		t.Errorf("the first snapshot is %s, want part of the prose before the object is whole", first)
	}

	if !reflect.DeepEqual(steps, result.Steps) {
		t.Fatalf("OnStep saw %+v, want one call each, as the result reports them: %+v", steps, result.Steps)
	}
	if len(steps) != 2 {
		t.Fatalf("OnStep was called %d times, want once per model call", len(steps))
	}
	wantUsage := []Usage{
		{Input: 10, Output: 5, CostUSD: (10*anthropicPrice.Input + 5*anthropicPrice.Output) / 1e6, Metered: true},
		{Input: 20, Output: 9, CostUSD: (20*anthropicPrice.Input + 9*anthropicPrice.Output) / 1e6, Metered: true},
	}
	for i, want := range []string{"tool-calls", "stop"} {
		if steps[i].Finish != want {
			t.Errorf("step %d's finish reason is %q, want %q", i+1, steps[i].Finish, want)
		}
		if steps[i].Usage != wantUsage[i] {
			t.Errorf("step %d's usage is %+v, want that call's own %+v", i+1, steps[i].Usage, wantUsage[i])
		}
	}
}

func TestACallbacksErrorEndsTheRunAndIsReturnedWithTheResultSoFar(t *testing.T) {
	t.Parallel()
	stopped := errors.New("the caller stopped the run")
	replies := func() []reply {
		return []reply{
			anthropicStream("tool_use", anthropicUsage{Input: 10, Output: 5}, anthropicToolUse("toolu_1", toolName, map[string]any{"path": "note.txt"})),
			anthropicStream("tool_use", anthropicUsage{Input: 20, Output: 9}, anthropicTexts(proseDeltas...), anthropicToolUse("toolu_2", toolName, map[string]any{"path": "other.txt"})),
			anthropicStream("end_turn", anthropicUsage{Input: 30, Output: 7}, anthropicText(`{"prose":"The note says plum."}`)),
		}
	}
	whole := newStandIn(t, replies()...)
	f := newFixture(t, whole, AnthropicMessages, 3)
	f.req.Final = json.RawMessage(proseSchema)
	if result, err := Run(context.Background(), f.req); err != nil || result.Fault != "" {
		t.Fatalf("the run no callback stops: %+v, %v", result, err)
	}
	if n := len(whole.requests()); n != 3 {
		t.Fatalf("the run no callback stops made %d model calls, want 3", n)
	}
	for _, c := range []struct {
		name  string
		set   func(*Request)
		bound int
		exact bool
	}{
		{name: "OnText", set: func(r *Request) { r.OnText = func(string) error { return stopped } }, bound: 3},
		{name: "OnPartial", set: func(r *Request) { r.OnPartial = func(int, json.RawMessage) error { return stopped } }, bound: 3},
		{name: "OnStep", set: func(r *Request) { r.OnStep = func(Step) error { return stopped } }, bound: 1, exact: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newStandIn(t, replies()...)
			f := newFixture(t, s, AnthropicMessages, 3)
			f.req.Final = json.RawMessage(proseSchema)
			c.set(&f.req)
			result, err := Run(context.Background(), f.req)
			if !errors.Is(err, stopped) {
				t.Fatalf("Run returned %v, want the callback's own error", err)
			}
			n := len(s.requests())
			if c.exact {
				if len(result.Steps) != 1 || n != 1 {
					t.Fatalf("the result carries %d steps and %d model calls were made, want one of each: the callback's error cancels the run before the next call: %+v", len(result.Steps), n, result.Steps)
				}
			} else if len(result.Steps) < 1 || len(result.Steps) > n || n > c.bound {
				t.Fatalf("the result carries %d steps of %d model calls made, want 1 <= steps <= calls <= %d: %+v", len(result.Steps), n, c.bound, result.Steps)
			}
			if first := (Usage{Input: 10, Output: 5, CostUSD: (10*anthropicPrice.Input + 5*anthropicPrice.Output) / 1e6, Metered: true}); result.Steps[0].Usage != first {
				t.Errorf("the first step's usage is %+v, want the first call's own %+v", result.Steps[0].Usage, first)
			}
			var want Usage
			for _, step := range result.Steps {
				want = SumUsage(want, step.Usage)
			}
			if result.Usage != want {
				t.Errorf("the result's usage is %+v, want the finished steps' %+v", result.Usage, want)
			}
			if !result.Usage.Metered || result.Usage.Input == 0 {
				t.Errorf("the result's usage is %+v, want what the calls that finished spent", result.Usage)
			}
		})
	}
}

func TestOnPartialIsToldTheCallEachSnapshotIsOf(t *testing.T) {
	t.Parallel()
	replies := []string{`{"prose":"Reading the note."}`, `{"prose":"The note says plum."}`, strings.Join(proseDeltas, "")}
	s := newStandIn(t,
		anthropicStream("tool_use", anthropicUsage{Input: 10, Output: 5},
			anthropicTexts(`{"prose":"Reading `, `the note."}`), anthropicToolUse("toolu_1", toolName, map[string]any{"path": "note.txt"})),
		anthropicStream("end_turn", anthropicUsage{Input: 20, Output: 9}, anthropicTexts(`{"prose":"The note `, `says plum."}`)),
		anthropicStream("end_turn", anthropicUsage{Input: 30, Output: 7}, anthropicTexts(proseDeltas...)),
	)
	f := newFixture(t, s, AnthropicMessages, 3)
	asked := false
	f.req.Final, f.req.AskAgain = json.RawMessage(proseSchema), 1
	f.req.Check = func(json.RawMessage) error {
		if asked {
			return nil
		}
		asked = true
		return errors.New(askAgainSentence)
	}
	var calls []int
	var partials []json.RawMessage
	f.req.OnPartial = func(call int, snapshot json.RawMessage) error {
		calls, partials = append(calls, call), append(partials, snapshot)
		return nil
	}
	result, err := Run(context.Background(), f.req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Fault != "" || len(result.Steps) != 3 || result.Steps[1].AskedAgain != askAgainSentence {
		t.Fatalf("result %+v (%s), want three calls, the second asked again, and no fault", result, result.Detail)
	}
	if !slices.IsSorted(calls) || !slices.Equal(slices.Compact(slices.Clone(calls)), []int{0, 1, 2}) {
		t.Fatalf("OnPartial was told the snapshots are of the calls %v, want each call's, 0, 1 and 2, in order", calls)
	}
	lasts := make([]json.RawMessage, len(replies))
	for i, call := range calls {
		lasts[call] = partials[i]
	}
	for call, reply := range replies {
		if !sameJSON(t, lasts[call], []byte(reply)) {
			t.Errorf("call %d's last snapshot is %s, want its whole reply %s", call, lasts[call], reply)
		}
	}
	if !sameJSON(t, lasts[2], result.Value) {
		t.Errorf("the last snapshot is %s, want the run's value %s", lasts[2], result.Value)
	}
}

func TestToolCallsAreNumberedInTheModelsOrderFromFirstToolIndex(t *testing.T) {
	t.Parallel()
	const first = 7
	want := []ToolCall{{ID: "toolu_a", Index: first + 1}, {ID: "toolu_b", Index: first + 2}, {ID: "toolu_c", Index: first + 3}}
	s := newStandIn(t,
		anthropicStream("tool_use", anthropicUsage{Output: 3},
			anthropicToolUse("toolu_a", toolName, map[string]any{"path": "a.txt"}),
			anthropicToolUse("toolu_b", toolName, map[string]any{"path": "b.txt"}),
			anthropicToolUse("toolu_c", toolName, map[string]any{"path": "c.txt"})),
		anthropicStream("end_turn", anthropicUsage{Output: 2}, anthropicText("All three read.")),
	)
	f := newFixture(t, s, AnthropicMessages, 2)
	f.req.FirstToolIndex = first
	if result, err := Run(t.Context(), f.req); err != nil || result.Fault != "" {
		t.Fatalf("Run: %+v, %v", result, err)
	}
	got := f.tool.made()
	if !slices.EqualFunc(got, want, func(a, b ToolCall) bool { return a.Index == b.Index && a.ID == b.ID }) {
		t.Fatalf("ran the calls %+v, want the model's order and indexes %+v", got, want)
	}
}

func takeTurn(ctx context.Context, o *callOrder, id string, ran chan<- string, release <-chan struct{}) {
	go func() {
		o.take(ctx, id)
		ran <- id
		<-release
		o.give(id)
	}()
}

func requireWaiting(t *testing.T, o *callOrder, ran chan string, want ...string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the calls %v to wait for their turns", want), func() ([]string, bool) {
		o.mu.Lock()
		defer o.mu.Unlock()
		ids := make([]string, len(o.waiting))
		for i, w := range o.waiting {
			ids[i] = w.id
		}
		return ids, slices.Equal(ids, want) || len(ran) > 0
	})
	if len(ran) > 0 {
		t.Fatalf("%s took its turn, want %v all waiting", <-ran, want)
	}
}

func TestCallOrderRunsAStepsCallsInTheModelsOrderWhateverOrderTheyCome(t *testing.T) {
	t.Parallel()
	var o callOrder
	ids := []string{"c1", "c2", "c3", "c4", "c5", "c6", "c7", "c8"}
	for _, id := range ids {
		o.announce(id)
	}
	o.take(context.Background(), "unannounced")
	ran := make(chan string, len(ids))
	release := make(chan struct{})
	close(release)
	var came []string
	for _, id := range slices.Backward(ids) {
		takeTurn(context.Background(), &o, id, ran, release)
		came = append(came, id)
		requireWaiting(t, &o, ran, came...)
	}
	o.give("unannounced")
	var order []string
	for range ids {
		order = append(order, testwait.Receive(t, "the next call of the step to take its turn", ran))
	}
	if !slices.Equal(order, ids) {
		t.Fatalf("the calls ran in the order %v, having come in the order %v; want the model's order %v", order, came, ids)
	}
}

func TestCallOrderForgetsTheCallsAnEarlierStepNeverRan(t *testing.T) {
	t.Parallel()
	var o callOrder
	o.announce("a1")
	o.announce("a2")
	o.forget()
	o.announce("b1")
	o.announce("b2")
	ran := make(chan string, 2)
	release := make(chan struct{})
	takeTurn(context.Background(), &o, "b2", ran, release)
	requireWaiting(t, &o, ran, "b2")
	takeTurn(context.Background(), &o, "b1", ran, release)
	if first := testwait.Receive(t, "b1 to take its turn, which the earlier step's a1 and a2 must not hold", ran); first != "b1" {
		t.Fatalf("%s took the first turn of the step, want b1", first)
	}
	close(release)
	if second := testwait.Receive(t, "b2 to take its turn once b1 gave it back", ran); second != "b2" {
		t.Fatalf("%s took the second turn of the step, want b2", second)
	}
}

func TestCallOrderRunsACallWhoseContextEndedOnceNoCallRuns(t *testing.T) {
	t.Parallel()
	var o callOrder
	for _, id := range []string{"c1", "c2", "c3"} {
		o.announce(id)
	}
	ran := make(chan string, 2)
	release := make(chan struct{})
	takeTurn(context.Background(), &o, "c1", ran, release)
	if first := testwait.Receive(t, "c1 to take its turn", ran); first != "c1" {
		t.Fatalf("%s took the first turn of the step, want c1", first)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	takeTurn(ctx, &o, "c3", ran, release)
	requireWaiting(t, &o, ran, "c3")
	cancel()
	seen := testwait.Until(t, "c3 to see its context end", func() (string, bool) {
		o.mu.Lock()
		defer o.mu.Unlock()
		switch {
		case len(o.waiting) == 0:
			return "c3 took the turn", true
		case o.waiting[0].late:
			return "c3 waits for c1 alone", true
		}
		return "c3 waits for c2", false
	})
	if seen != "c3 waits for c1 alone" {
		t.Fatalf("%s while c1 held it, want it to wait for c1 to give it back", seen)
	}
	close(release)
	if next := testwait.Receive(t, "c3 to take its turn once c1 gave it back, though c2 never came", ran); next != "c3" {
		t.Fatalf("%s took the turn after c1, want c3", next)
	}
}

func TestCallOrderRunsACallNeverAnnouncedOnceNoCallRuns(t *testing.T) {
	t.Parallel()
	var o callOrder
	o.announce("a1")
	o.announce("a2")
	ran := make(chan string, 2)
	release := make(chan struct{})
	takeTurn(context.Background(), &o, "unannounced", ran, release)
	if first := testwait.Receive(t, "the call never announced to take its turn, which a1 and a2 must not hold", ran); first != "unannounced" {
		t.Fatalf("%s took the first turn, want the call never announced", first)
	}
	takeTurn(context.Background(), &o, "a1", ran, release)
	requireWaiting(t, &o, ran, "a1")
	close(release)
	if next := testwait.Receive(t, "a1 to take its turn once the call never announced gave it back", ran); next != "a1" {
		t.Fatalf("%s took the turn after the call never announced, want a1", next)
	}
}

func TestAToolErrorAndAnUnknownToolGoBackToTheModel(t *testing.T) {
	t.Parallel()
	s := newStandIn(t,
		anthropicStream("tool_use", anthropicUsage{Output: 4},
			anthropicToolUse("toolu_1", toolName, map[string]any{"path": "gone.txt"}),
			anthropicToolUse("toolu_2", "write", map[string]any{"path": "note.txt"})),
		anthropicStream("end_turn", anthropicUsage{Output: 6}, anthropicText("The note is gone.")),
	)
	f := newFixture(t, s, AnthropicMessages, 2)
	refused := f.req.Tools[0]
	refused.Run = func(context.Context, ToolCall) (string, bool) { return "gone.txt is not there", true }
	f.req.Tools = []Tool{refused}
	result, err := Run(context.Background(), f.req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Fault != "" || result.Text != "The note is gone." {
		t.Fatalf("result %+v, want the answer and no fault: %s", result, result.Detail)
	}
	got := s.requests()
	if len(got) != 2 {
		t.Fatalf("%d model calls, want 2: both results go back to the model", len(got))
	}
	sent := messages(t, got[1])
	results := map[string]map[string]any{}
	for _, b := range blocks(sent[len(sent)-1]) {
		if b["type"] == "tool_result" {
			results[b["tool_use_id"].(string)] = b
		}
	}
	if len(results) != 2 {
		t.Fatalf("the second call carries %d tool results, want both: %v", len(results), sent[len(sent)-1])
	}
	if refusal := results["toolu_1"]; refusal["is_error"] != true || !strings.Contains(toolResultText(refusal), "gone.txt is not there") {
		t.Errorf("the refused call went back as %v, want the tool's reason marked as an error", refusal)
	}
	if unknown := results["toolu_2"]; unknown["is_error"] != true || !strings.Contains(toolResultText(unknown), "write") {
		t.Errorf("the unknown tool's call went back as %v, want an error naming the tool", unknown)
	}
}

func toolResultText(block map[string]any) string {
	switch content := block["content"].(type) {
	case string:
		return content
	case []any:
		var texts []string
		for _, part := range content {
			if part, ok := part.(map[string]any); ok && part["type"] == "text" {
				texts = append(texts, part["text"].(string))
			}
		}
		return strings.Join(texts, "\n")
	}
	return ""
}
