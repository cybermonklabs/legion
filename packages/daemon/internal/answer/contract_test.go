package answer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/omprpc"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

var (
	ghView      = toolUse{id: "call_gh_1", name: "gh", input: `{"args":["pr","view","7","--repo","acme/widgets"]}`}
	firstReply  = toolUse{id: "call_reply_1", name: "reply", input: `{"kind":"answered","text":"FIRST: the code word is plum, and acme/widgets#7 is open at 4f2a9c1.","needs":""}`}
	secondReply = toolUse{id: "call_reply_2", name: "reply", input: `{"kind":"answered","text":"SECOND: a reply that must never run.","needs":""}`}
)

func TestAnswerContractOnEachAPI(t *testing.T) {
	t.Parallel()
	for _, api := range []apiCase{anthropicMessages, openaiResponses, openaiCompletions, appendOnlyResponses()} {
		t.Run(api.api+" "+api.model, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, api, withAgentTools("read"))
			before := len(r.stand.requests())
			r.stand.then(
				step{body: api.calls(standInUsage, ghView)},
				step{body: api.calls(standInUsage, firstReply, secondReply)},
			)
			reply := r.answer(r.request())
			if reply.Fault != "" || reply.Kind != Answered || !strings.HasPrefix(reply.Text, "FIRST:") {
				t.Fatalf("reply = %+v; want the first reply, answered", reply)
			}
			if running := processesResuming(t, r.session); len(running) > 0 {
				t.Fatalf("Oh My Pi processes still resume the session after the answer: %v", running)
			}
			requests := r.stand.requests()[before:]
			if len(requests) != 2 {
				t.Fatalf("the stand-in got %d model requests for the answer; want 2 (the gh call's, then the replies')", len(requests))
			}
			first, second := requests[0].body, requests[1].body
			for _, text := range []string{"Legion resumed your conversation for one message to you", "head 4f2a9c1", r.request().Question.Text, "the code word is plum"} {
				if !holds(first, text) {
					t.Errorf("the answer's first request does not hold %q:\n%.3000s", text, first)
				}
			}
			offered := toolNames(t, first)
			if api.appendOnly {
				if !slices.Contains(offered, "read") {
					t.Errorf("the answer's first request declares %v; want the read its session first sent, kept", offered)
				}
				offered = appendedTools(t, r.stand.requests()[before-1].body, first)
			}
			if !slices.Equal(offered, []string{"gh", "reply"}) {
				t.Errorf("the answer's first request offers %v; want gh and reply", offered)
			}
			if !holds(second, r.gh.output) {
				t.Errorf("the request after the gh call does not hold its output %q:\n%.3000s", r.gh.output, second)
			}
			if got := r.gh.made(); len(got) != 1 || got[0].Seq != 1 || got[0].N != 1 || got[0].Args != `["pr","view","7","--repo","acme/widgets"]` {
				t.Errorf("gh calls = %+v; want the one call, seq 1, number 1, with the stand-in's arguments", got)
			}
			for _, request := range requests {
				if got := request.header.Get("Authorization"); got != "Bearer "+agentKey {
					t.Errorf("a request's Authorization = %q; want the engine's key from answers.providers", got)
				}
				if api.api == anthropicMessages.api && request.header.Get("X-Api-Key") != agentKey {
					t.Errorf("a request's X-Api-Key = %q; want the engine's key in place of the agents' own", request.header.Get("X-Api-Key"))
				}
			}
			assertSessionHoldsTheAnswer(t, r.readSession(), r.request().Question.Text, r.gh.output)
		})
	}
}

func appendedTools(t *testing.T, sent, next []byte) []string {
	t.Helper()
	type request struct {
		Tools json.RawMessage   `json:"tools"`
		Input []json.RawMessage `json:"input"`
	}
	decode := func(body []byte) request {
		var r request
		if err := json.Unmarshal(body, &r); err != nil {
			t.Fatalf("decode a model request: %v", err)
		}
		return r
	}
	before, after := decode(sent), decode(next)
	kept := len(before.Input)
	same := func(a, b json.RawMessage) bool { return bytes.Equal(a, b) }
	if len(after.Input) < kept || !same(before.Tools, after.Tools) || !slices.EqualFunc(before.Input, after.Input[:kept], same) {
		t.Fatalf("the request changes the tools or the input its session sent before:\nsent: %s\nnext: %s", sent, next)
	}
	names := []string{}
	for _, item := range after.Input[kept:] {
		names = append(names, toolNames(t, item)...)
	}
	return names
}

func TestAnswerReplyOutOfFormIsAnErrorResult(t *testing.T) {
	t.Parallel()
	r := newRig(t, anthropicMessages)
	before := len(r.stand.requests())
	r.stand.then(
		step{body: anthropicMessages.calls(standInUsage, toolUse{id: "call_bad", name: "reply", input: `{"kind":"answered","text":"","needs":""}`})},
		step{body: anthropicMessages.calls(standInUsage, firstReply)},
	)
	reply := r.answer(r.request())
	if reply.Fault != "" || !strings.HasPrefix(reply.Text, "FIRST:") {
		t.Fatalf("reply = %+v; want the reply in form", reply)
	}
	requests := r.stand.requests()[before:]
	if len(requests) != 2 || !holds(requests[1].body, "Your reply is not in the reply form, so it reaches no one: a answered reply with no text") {
		t.Fatalf("the request after the reply out of form does not hold its refusal (%d requests)", len(requests))
	}
}

func TestAnswerReplyOutOfFormOnTheLastCallIsMalformed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, input, rule string
	}{
		{name: "a kind the form has not", input: `{"kind":"maybe","text":"Perhaps.","needs":""}`, rule: `the reply's kind "maybe" is none of the form's`},
		{name: "no kind", input: `{"text":"Perhaps.","needs":""}`, rule: "the reply has no kind or no text"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, anthropicMessages, withBounds(func(b *config.AnswerBounds) { b.ModelCalls = 1 }))
			before := len(r.stand.requests())
			r.stand.then(step{body: anthropicMessages.calls(standInUsage, toolUse{id: "call_bad", name: "reply", input: tc.input})})
			reply := r.answer(r.request())
			if reply.Fault != Malformed || reply.Kind != NotAnswered || reply.Text != "" || reply.Calls != 1 || !strings.Contains(reply.Detail, tc.rule) {
				t.Fatalf("reply = %+v; want the malformed fault naming %q after the one model call, and nothing to post", reply, tc.rule)
			}
			if want := anthropicCallUsage; reply.Usage != want {
				t.Errorf("reply's usage = %+v; want %+v, the one call's", reply.Usage, want)
			}
			if got := len(r.stand.requests()) - before; got != 1 {
				t.Errorf("the stand-in got %d model requests for the answer; want the one", got)
			}
		})
	}
}

func TestAnswerReplyOhMyPiRefusesOnTheLastCallIsMalformed(t *testing.T) {
	t.Parallel()
	const refusal = `Oh My Pi refused the reply call on the answer's last allowed model call: Validation failed for tool "reply": Tool call arguments are not valid JSON.`
	r := newRig(t, anthropicMessages, withBounds(func(b *config.AnswerBounds) { b.ModelCalls = 1 }))
	r.stand.then(step{body: anthropicStream("tool_use", standInUsage, anthropicToolUseCut(firstReply))}, pastTheBound(anthropicMessages))
	reply := r.answer(r.request())
	if reply.Fault != Malformed || reply.Kind != NotAnswered || reply.Text != "" || reply.Calls != 1 || !strings.HasPrefix(reply.Detail, refusal) {
		t.Fatalf("reply = %+v; want the malformed fault with Oh My Pi's refusal %q after the one model call, and nothing to post", reply, refusal)
	}
	if want := anthropicCallUsage; reply.Usage != want {
		t.Errorf("reply's usage = %+v; want %+v, the refused call's", reply.Usage, want)
	}
}

func TestAnswerProviderFailureAfterAReplyCallOnTheLastCall(t *testing.T) {
	t.Parallel()
	const stopped = "The stand-in stopped this response partway."
	const overloaded = "The stand-in is overloaded."
	for _, tc := range []struct {
		name   string
		api    apiCase
		body   string
		fault  Fault
		detail string
		usage  Usage
	}{
		{name: "a provider error", api: anthropicMessages, fault: ProviderError, detail: stopped, usage: anthropicFailedCallUsage,
			body: anthropicStreamFailed(`{"type":"invalid_request_error","message":`+quote(stopped)+`}`, standInUsage, anthropicToolUse(firstReply))},
		{name: "an error Oh My Pi tries again", api: anthropicMessages, fault: ProviderError, detail: overloaded, usage: anthropicFailedCallUsage,
			body: anthropicStreamFailed(`{"type":"overloaded_error","message":`+quote(overloaded)+`}`, standInUsage, anthropicText("Looking at the pull request."))},
		{name: "an OpenAI Responses provider error", api: openaiResponses, fault: ProviderError, detail: stopped, usage: responsesFailedCallUsage,
			body: responsesStreamFailed(openaiResponses.model, standInUsage, `{"code":"invalid_prompt","message":`+quote(stopped)+`}`, responsesFunctionCall("fc_0", firstReply))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, tc.api, withBounds(func(b *config.AnswerBounds) { b.ModelCalls = 1 }))
			r.stand.then(step{body: tc.body}, pastTheBound(tc.api))
			reply := r.answer(r.request())
			if reply.Fault != tc.fault || reply.Kind != NotAnswered || reply.Text != "" || reply.Calls != 1 || !strings.Contains(reply.Detail, tc.detail) {
				t.Fatalf("reply = %+v; want the %s fault naming %q after the one model call, and nothing to post", reply, tc.fault, tc.detail)
			}
			if reply.Usage != tc.usage {
				t.Errorf("reply's usage = %+v; want %+v, the failed call's", reply.Usage, tc.usage)
			}
		})
	}
}

func TestAReplyIsHeldUntilItsTurnsOtherCallsHaveTheirResults(t *testing.T) {
	r := &run{
		e: &Engine{answers: config.Answers{
			Prices: map[string]config.AnswerPrice{"anthropic/claude-sonnet-5-5": {Input: 3, Output: 15}},
			Bounds: config.AnswerBounds{ModelCalls: 5},
		}},
		log: slog.Default(), resulted: map[string]bool{},
	}
	frame := func(raw string) omprpc.Frame {
		var head struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal([]byte(raw), &head); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
		return omprpc.Frame{Type: head.Type, Raw: json.RawMessage(raw)}
	}
	first := `{"kind":"answered","text":"FIRST: posted the comment.","needs":""}`
	second := `{"kind":"answered","text":"SECOND: must never be taken.","needs":""}`
	steps := []struct {
		name, frame string
		over        bool
	}{
		{"the model call starts", `{"type":"message_start","message":{"role":"assistant","provider":"anthropic","model":"claude-sonnet-5-5","content":[]}}`, false},
		{"the model call ends with its three calls", `{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-sonnet-5-5","stopReason":"toolUse","usage":{"input":10,"output":5},"content":[` +
			`{"type":"toolCall","id":"call_gh","name":"gh","arguments":{"args":["pr","comment","7","--body","Done."]}},` +
			`{"type":"toolCall","id":"call_reply_1","name":"reply","arguments":` + first + `},` +
			`{"type":"toolCall","id":"call_reply_2","name":"reply","arguments":` + second + `}]}}`, false},
		{"the first reply is handed over", `{"type":"host_tool_call","id":"h1","toolCallId":"call_reply_1","toolName":"reply","arguments":` + first + `}`, false},
		{"the second reply is handed over", `{"type":"host_tool_call","id":"h2","toolCallId":"call_reply_2","toolName":"reply","arguments":` + second + `}`, false},
		{"the gh call's result message", `{"type":"message_end","message":{"role":"toolResult","toolCallId":"call_gh","toolName":"gh","isError":false,"content":[{"type":"text","text":"posted"}]}}`, false},
		{"the gh call's end", `{"type":"tool_execution_end","toolCallId":"call_gh","toolName":"gh","isError":false}`, true},
	}
	for _, step := range steps {
		end, over := r.handle(frame(step.frame))
		if over != step.over {
			t.Fatalf("after %s the answer is over %v (%+v); want %v", step.name, over, end, step.over)
		}
		if !over {
			continue
		}
		if end.fault != "" || end.form == nil || !strings.HasPrefix(end.form.text, "FIRST:") {
			t.Fatalf("the answer ended %+v; want the first reply", end)
		}
	}
}

func TestAReplyBeforeAnotherCallOfItsTurnEndsOnceThatCallEnds(t *testing.T) {
	t.Parallel()
	const bound = 20 * time.Second
	r := newRig(t, anthropicMessages, withBounds(func(b *config.AnswerBounds) { b.Answer = bound }))
	r.stand.then(step{body: anthropicMessages.calls(standInUsage, firstReply, ghView)})
	start := time.Now()
	reply := r.answer(r.request())
	if reply.Fault != "" || !strings.HasPrefix(reply.Text, "FIRST:") || reply.Calls != 1 {
		t.Fatalf("reply = %+v; want the first reply after one model call", reply)
	}
	if took := time.Since(start); took >= bound/2 {
		t.Errorf("the answer took %s; want it ended at the gh call's end, not near its %s bound", took, bound)
	}
	if calls := r.gh.made(); len(calls) != 1 {
		t.Errorf("gh calls = %v; want the one the turn made", calls)
	}
}

func TestAnswerWithoutAReplyInFormPostsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		steps func(api apiCase) []step
		fault Fault
	}{
		{name: "replies out of form", fault: Malformed, steps: func(api apiCase) []step {
			return []step{
				{body: api.calls(standInUsage, toolUse{id: "call_bad_1", name: "reply", input: `{"kind":"not_answered","text":"I cannot say.","needs":""}`})},
				{body: api.calls(standInUsage, toolUse{id: "call_bad_2", name: "reply", input: `{"kind":"maybe","text":"Perhaps.","needs":""}`})},
				{body: api.text("The code word is plum.", standInUsage)},
			}
		}},
		{name: "no reply", fault: NoReply, steps: func(api apiCase) []step {
			return []step{{body: api.text("The code word is plum.", standInUsage)}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, anthropicMessages)
			r.stand.then(tc.steps(anthropicMessages)...)
			reply := r.answer(r.request())
			if reply.Fault != tc.fault || reply.Kind != NotAnswered || reply.Text != "" || reply.Needs != "" {
				t.Fatalf("reply = %+v; want the %s fault and nothing to post", reply, tc.fault)
			}
		})
	}
}

func refusal() step {
	return step{body: responsesStreamFailed(openaiResponses.model, standInUsage, `{"code":"cyber_policy","message":"This content was flagged for possible cybersecurity risk. If this seems wrong, try rephrasing your request."}`)}
}

var fallbackChain = fmt.Sprintf(`{%q:[%q]}`, openaiResponses.provider+"/"+openaiResponses.model, anthropicMessages.provider+"/"+anthropicMessages.model)

var secondPrice = config.AnswerPrice{Input: 1, Output: 5, CacheWrite: 1.25, CacheRead: 0.1}

func TestARefusedCallMovesTheAnswerToTheNextModelOfItsChain(t *testing.T) {
	t.Parallel()
	r := newRig(t, openaiResponses, withSecondProvider(anthropicMessages, &secondPrice), withBounds(func(b *config.AnswerBounds) { b.ModelCalls = 2 }))
	before := len(r.stand.requests())
	r.stand.then(refusal())
	r.second.then(step{body: anthropicMessages.calls(standInUsage, firstReply)})
	req := r.request()
	req.FallbackChains = parsedFallbackChains(t, fallbackChain, "{}")
	reply := r.answer(req)
	if reply.Fault != "" || reply.Kind != Answered || !strings.HasPrefix(reply.Text, "FIRST:") || reply.Calls != 2 || reply.Model != "openai/gpt-5.2" {
		t.Fatalf("reply = %+v; want the first reply after two model calls, on the session's model openai/gpt-5.2", reply)
	}
	if got := len(r.stand.requests()) - before; got != 1 {
		t.Errorf("the first stand-in got %d model requests for the answer; want the refused one alone", got)
	}
	if got := r.second.requests(); len(got) != 1 || got[0].header.Get("Authorization") != "Bearer "+agentKey {
		t.Errorf("the second stand-in got %d model requests; want the one the answer moved to it, with the engine's key", len(got))
	}
	if want := responsesFailedCallUsage.plus(anthropicCallUsage); reply.Usage != want {
		t.Errorf("usage = %+v; want %+v, the refused call's and the reply's", reply.Usage, want)
	}
	session := r.answers.Prices["openai/gpt-5.2"]
	cost := (1000*session.Input+200*session.Output+300*session.CacheRead)/1e6 +
		(1000*secondPrice.Input+200*secondPrice.Output+300*secondPrice.CacheRead+50*secondPrice.CacheWrite)/1e6
	if math.Abs(reply.CostUSD-cost) > 1e-12 {
		t.Errorf("cost = %v USD; want %v, each call at its own model's answers.prices", reply.CostUSD, cost)
	}
}

func TestFallbackChainKeyOrderDecidesTiedModelSelection(t *testing.T) {
	t.Parallel()
	const plain = `"openai/gpt-5.2":["anthropic/claude-haiku-5-5"]`
	const spaced = `" openai/gpt-5.2":["anthropic/claude-sonnet-5-5"]`
	for _, tc := range []struct {
		name, chains, model string
	}{
		{name: "plain before spaced", chains: "{" + plain + "," + spaced + "}", model: "claude-haiku-5-5"},
		{name: "spaced before plain", chains: "{" + spaced + "," + plain + "}", model: "claude-sonnet-5-5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, openaiResponses, withSecondProvider(anthropicMessages, &secondPrice),
				func(r *rig) {
					routes, err := os.ReadFile(r.answers.RoutesFile)
					if err != nil {
						t.Fatal(err)
					}
					writeFile(t, r.answers.RoutesFile, string(routes)+
						"      - id: claude-haiku-5-5\n"+
						"        name: Other fallback stand-in\n"+
						"        reasoning: false\n"+
						"        maxTokens: 128000\n")
					r.answers.Prices["anthropic/claude-haiku-5-5"] = secondPrice
				},
				withBounds(func(b *config.AnswerBounds) { b.ModelCalls = 2 }))
			before := len(r.stand.requests())
			r.stand.then(refusal())
			r.second.then(step{body: anthropicMessages.calls(standInUsage, firstReply)})
			req := r.request()
			req.FallbackChains = parsedFallbackChains(t, tc.chains, "{}")
			reply := r.answer(req)
			if reply.Fault != "" || reply.Kind != Answered || !strings.HasPrefix(reply.Text, "FIRST:") || reply.Calls != 2 {
				t.Fatalf("reply = %+v; want the fallback model's reply after two model calls", reply)
			}
			if got := len(r.stand.requests()) - before; got != 1 {
				t.Errorf("the first stand-in got %d model requests for the answer; want the refused one alone", got)
			}
			requests := r.second.requests()
			if len(requests) != 1 {
				t.Fatalf("the second stand-in got %d model requests; want the fallback call alone", len(requests))
			}
			var request struct {
				Model string `json:"model"`
			}
			if err := json.Unmarshal(requests[0].body, &request); err != nil {
				t.Fatal(err)
			}
			if request.Model != tc.model {
				t.Errorf("fallback model = %q for chains %s; want %q, selected by the first key", request.Model, tc.chains, tc.model)
			}
			t.Logf("chains %s answered on anthropic/%s", tc.chains, request.Model)
		})
	}
}

func TestARoleKeyedChainReachesTheAnswerThroughTheRequestsRoleAssignment(t *testing.T) {
	t.Parallel()
	r := newRig(t, openaiResponses, withSecondProvider(anthropicMessages, &secondPrice), withBounds(func(b *config.AnswerBounds) { b.ModelCalls = 2 }))
	work := filepath.Join(r.dir, "agent-work")
	if entries, err := os.ReadDir(work); err != nil || len(entries) != 0 {
		t.Fatalf("the agent's working copy %s holds %v (%v); want it empty, with no project settings to assign vision", work, entries, err)
	}
	before := len(r.stand.requests())
	r.stand.then(refusal())
	r.second.then(step{body: anthropicMessages.calls(standInUsage, firstReply)})
	session := openaiResponses.provider + "/" + openaiResponses.model
	req := r.request()
	req.FallbackChains = parsedFallbackChains(t, fmt.Sprintf(`{"vision":[%q]}`, anthropicMessages.provider+"/"+anthropicMessages.model),
		fmt.Sprintf(`{"vision":%q}`, session))
	reply := r.answer(req)
	if reply.Fault != "" || reply.Kind != Answered || !strings.HasPrefix(reply.Text, "FIRST:") || reply.Calls != 2 || reply.Model != session {
		t.Fatalf("reply = %+v; want the second model's first reply after two model calls, on the session's model %s", reply, session)
	}
	if got := len(r.stand.requests()) - before; got != 1 {
		t.Errorf("the first stand-in got %d model requests for the answer; want the refused one alone", got)
	}
	if got := len(r.second.requests()); got != 1 {
		t.Errorf("the second stand-in got %d model requests; want the one the answer moved to it", got)
	}
}

func TestAnAnswerAssignedTheDefaultRoleStartsOnTheSessionsModel(t *testing.T) {
	t.Parallel()
	r := newRig(t, openaiResponses, withSecondProvider(anthropicMessages, &secondPrice))
	before := len(r.stand.requests())
	r.stand.then(step{body: openaiResponses.calls(standInUsage, firstReply)})
	session := openaiResponses.provider + "/" + openaiResponses.model
	req := r.request()
	req.FallbackChains = parsedFallbackChains(t, fmt.Sprintf(`{"default":[%q]}`, session),
		fmt.Sprintf(`{"default":%q}`, anthropicMessages.provider+"/"+anthropicMessages.model))
	reply := r.answer(req)
	if reply.Fault != "" || reply.Kind != Answered || !strings.HasPrefix(reply.Text, "FIRST:") || reply.Calls != 1 || reply.Model != session {
		t.Fatalf("reply = %+v; want the first reply after one model call, on the session's model %s", reply, session)
	}
	requests := r.stand.requests()[before:]
	if len(requests) != 1 {
		t.Fatalf("the first stand-in got %d model requests for the answer; want the one model call", len(requests))
	}
	var request struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(requests[0].body, &request); err != nil {
		t.Fatal(err)
	}
	if request.Model != openaiResponses.model {
		t.Errorf("the answer's model call named model %q; want the session's %q", request.Model, openaiResponses.model)
	}
	if got := len(r.second.requests()); got != 0 {
		t.Errorf("the second stand-in got %d model requests; want none", got)
	}
}

func TestAnAnswerInheritsTheDefaultChainThroughEveryAssignedRole(t *testing.T) {
	t.Parallel()
	r := newRig(t, openaiResponses, withSecondProvider(anthropicMessages, &secondPrice),
		withBounds(func(b *config.AnswerBounds) { b.ModelCalls = 2 }))
	before := len(r.stand.requests())
	held, release := make(chan struct{}), make(chan struct{})
	refused := refusal()
	refused.during = func() { close(held); <-release }
	r.stand.then(refused)
	r.second.then(step{body: anthropicMessages.calls(standInUsage, firstReply)})
	req := r.request()
	req.FallbackChains = parsedFallbackChains(t, `{"default":["openai/no-route-model"]}`,
		`{"plan":"openai/gpt-5.2","default":"anthropic/claude-sonnet-5-5"}`)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	replies := make(chan Reply, 1)
	go func() {
		reply, err := r.engine.Answer(ctx, req)
		if err != nil {
			t.Error(err)
		}
		replies <- reply
	}()
	func() {
		defer close(release)
		testwait.Receive(t, "the inherited-default answer to reach its first model call", held)
		documents := readAnswerSettings(t, r.engine)
		if len(documents) != 1 {
			t.Fatalf("the running answer has %d settings files; want one", len(documents))
		}
		assertSettingsKeyOrder(t, "modelRoles", documents[0].ModelRoles, "plan", "default", "judge")
		assertSettingsKeyOrder(t, "retry.fallbackChains", documents[0].Retry.FallbackChains, "default", "judge")
	}()
	reply := testwait.Receive(t, "the inherited-default answer's reply", replies)
	if reply.Fault != ProviderError || reply.Kind != NotAnswered || reply.Text != "" || reply.Calls != 1 {
		t.Errorf("reply = %+v; want provider_error after the one refused call, not an answer on default's primary", reply)
	}
	if got := len(r.stand.requests()) - before; got != 1 {
		t.Errorf("the first stand-in got %d model requests; want the refused one alone", got)
	}
	if got := len(r.second.requests()); got != 0 {
		t.Errorf("the second stand-in got %d model requests; want none for the inherited default chain", got)
	}
}

func TestAnExplicitEmptyRoleChainDoesNotInheritTheDefaultChain(t *testing.T) {
	t.Parallel()
	r := newRig(t, openaiResponses, withSecondProvider(anthropicMessages, &secondPrice),
		withBounds(func(b *config.AnswerBounds) { b.ModelCalls = 2 }))
	before := len(r.stand.requests())
	r.stand.then(refusal())
	r.second.then(step{body: anthropicMessages.calls(standInUsage, firstReply)})
	req := r.request()
	req.FallbackChains = parsedFallbackChains(t, `{"default":["anthropic/claude-sonnet-5-5"],"plan":[]}`,
		`{"plan":"openai/gpt-5.2","default":"anthropic/claude-sonnet-5-5"}`)
	reply := r.answer(req)
	if reply.Fault != ProviderError || reply.Kind != NotAnswered || reply.Text != "" || reply.Calls != 1 {
		t.Errorf("reply = %+v; want provider_error after the one refused call, with plan's explicit empty chain", reply)
	}
	if got := len(r.stand.requests()) - before; got != 1 {
		t.Errorf("the first stand-in got %d model requests; want the refused one alone", got)
	}
	if got := len(r.second.requests()); got != 0 {
		t.Errorf("the second stand-in got %d model requests; want none with plan's explicit empty chain", got)
	}
}

func TestAnArrayRoleMatchesTheAgentsReferenceRun(t *testing.T) {
	t.Parallel()
	r := newRig(t, openaiResponses, withSecondProvider(anthropicMessages, &secondPrice),
		withAgentRole("plan"), withBounds(func(b *config.AnswerBounds) { b.ModelCalls = 2 }))
	compareFallbackWithReference(t, r, `{"default":["openai/no-route-model"]}`,
		`{"plan":["openai/gpt-5.2","anthropic/claude-sonnet-5-5"],"default":"anthropic/claude-sonnet-5-5"}`,
		func(document settingsDocument) {
			assertSettingsKeyOrder(t, "modelRoles", document.ModelRoles, "plan", "default", "judge")
			var roles struct {
				Plan yaml.Node `yaml:"plan"`
			}
			if err := document.ModelRoles.Decode(&roles); err != nil {
				t.Fatal(err)
			}
			var selectors []string
			if roles.Plan.Kind == yaml.SequenceNode {
				if err := roles.Plan.Decode(&selectors); err != nil {
					t.Fatal(err)
				}
			}
			if roles.Plan.Kind != yaml.SequenceNode ||
				!slices.Equal(selectors, []string{"openai/gpt-5.2", "anthropic/claude-sonnet-5-5"}) {
				t.Errorf("modelRoles.plan kind = %v, selectors = %q; want a YAML sequence of both selectors",
					roles.Plan.Kind, selectors)
			}
		})
}

func TestANullRoleMatchesTheAgentsReferenceRun(t *testing.T) {
	t.Parallel()
	r := newRig(t, openaiResponses, withSecondProvider(anthropicMessages, &secondPrice),
		withBounds(func(b *config.AnswerBounds) { b.ModelCalls = 2 }))
	writeFile(t, filepath.Join(r.dir, "agent-work", ".omp", "config.yml"), "modelRoles:\n  plan: openai/gpt-5.2\n")
	compareFallbackWithReference(t, r, `{"plan":["anthropic/claude-sonnet-5-5"]}`, `{"plan":null}`, nil)
}

func compareFallbackWithReference(t *testing.T, r *rig, chains, roles string, observe func(settingsDocument)) {
	t.Helper()
	original, err := os.ReadFile(r.sessionFile)
	if err != nil {
		t.Fatal(err)
	}
	referenceSessions := t.TempDir()
	if err := os.WriteFile(filepath.Join(referenceSessions, filepath.Base(r.sessionFile)), original, 0o600); err != nil {
		t.Fatal(err)
	}
	overlay := `{"modelRoles":` + roles + `,"retry":{"fallbackChains":` + chains + `}}`
	beforeFirst, beforeSecond := len(r.stand.requests()), len(r.second.requests())
	held, release := make(chan struct{}), make(chan struct{})
	refused := refusal()
	refused.during = func() { close(held); <-release }
	r.stand.then(refused)
	r.second.then(step{body: anthropicMessages.text("The fallback answered.", standInUsage)})
	req := r.request()
	req.FallbackChains = parsedFallbackChains(t, chains, roles)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	replies := make(chan Reply, 1)
	go func() {
		reply, err := r.engine.Answer(ctx, req)
		if err != nil {
			t.Error(err)
		}
		replies <- reply
	}()
	func() {
		defer close(release)
		testwait.Receive(t, "the answer to reach its first model call for reference comparison", held)
		if observe != nil {
			documents := readAnswerSettings(t, r.engine)
			if len(documents) != 1 {
				t.Fatalf("the running answer has %d settings files; want one", len(documents))
			}
			observe(documents[0])
		}
	}()
	reply := testwait.Receive(t, "the answer's reply", replies)
	answerModels := modelCallSequence(t, r, beforeFirst, beforeSecond)
	beforeFirst, beforeSecond = len(r.stand.requests()), len(r.second.requests())
	r.stand.then(refusal())
	r.second.then(step{body: anthropicMessages.text("The fallback answered.", standInUsage)})
	reference := r.referenceFallback(referenceSessions, overlay, req.Question.Text)
	referenceModels := modelCallSequence(t, r, beforeFirst, beforeSecond)
	t.Logf("answer model calls = %q; reference model calls = %q", answerModels, referenceModels)
	if !slices.Equal(answerModels, referenceModels) {
		t.Errorf("answer model calls = %q; reference model calls = %q; want the same sequence", answerModels, referenceModels)
	}
	if !slices.Equal(referenceModels, []string{"openai/gpt-5.2"}) || reference.Status != omprpc.PromptFailed {
		t.Errorf("reference = %+v, models = %q; want the refused OpenAI call alone", reference, referenceModels)
	}
	if reply.Fault != ProviderError || reply.Kind != NotAnswered || reply.Calls != 1 {
		t.Errorf("answer = %+v; want provider_error after one call, as in the reference", reply)
	}
}

func modelCallSequence(t *testing.T, r *rig, beforeFirst, beforeSecond int) []string {
	t.Helper()
	type call struct {
		at    time.Time
		model string
	}
	var calls []call
	for _, endpoint := range []struct {
		provider string
		requests []*captured
	}{
		{r.stand.api.provider, r.stand.requests()[beforeFirst:]},
		{r.second.api.provider, r.second.requests()[beforeSecond:]},
	} {
		for _, request := range endpoint.requests {
			var body struct {
				Model string `json:"model"`
			}
			if err := json.Unmarshal(request.body, &body); err != nil {
				t.Fatal(err)
			}
			calls = append(calls, call{at: request.at, model: endpoint.provider + "/" + body.Model})
		}
	}
	slices.SortFunc(calls, func(a, b call) int { return a.at.Compare(b.at) })
	var models []string
	for _, call := range calls {
		models = append(models, call.model)
	}
	return models
}

func TestOverlappingAnswersKeepTheirOwnFallbackSettings(t *testing.T) {
	t.Parallel()
	r := newRig(t, openaiResponses, withSecondProvider(anthropicMessages, &secondPrice),
		withBounds(func(b *config.AnswerBounds) { b.ModelCalls = 2 }))
	secondSession, _ := r.anotherAgentSession()
	if secondSession == r.session {
		t.Fatal("the rig did not create a second session")
	}
	first := r.request()
	first.FallbackChains = parsedFallbackChains(t, `{"plan":[]}`,
		`{"plan":"openai/gpt-5.2","vision":"anthropic/claude-sonnet-5-5"}`)
	second := r.request()
	second.Agent.Session = secondSession
	second.Question.ID = "q-2"
	second.FallbackChains = parsedFallbackChains(t, `{"build":["anthropic/claude-sonnet-5-5"]}`,
		`{"build":"openai/gpt-5.2","smol":"anthropic/claude-sonnet-5-5"}`)
	before := len(r.stand.requests())
	release := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	replies := []chan Reply{make(chan Reply, 1), make(chan Reply, 1)}
	func() {
		defer close(release)
		for i, req := range []Request{first, second} {
			held := make(chan struct{})
			refused := refusal()
			refused.during = func() { close(held); <-release }
			r.stand.then(refused)
			go func() {
				reply, err := r.engine.Answer(ctx, req)
				if err != nil {
					t.Error(err)
				}
				replies[i] <- reply
			}()
			testwait.Receive(t, fmt.Sprintf("overlapping answer %d to reach its first model call", i+1), held)
		}
		documents := readAnswerSettings(t, r.engine)
		if len(documents) != 2 {
			t.Fatalf("the overlapping answers have %d settings files; want two", len(documents))
		}
		seen := make(map[string]bool)
		judge := strings.Join(judgeModels(r.answers.Prices), ", ")
		for _, document := range documents {
			var roles map[string]string
			var chains map[string][]string
			if err := document.ModelRoles.Decode(&roles); err != nil {
				t.Fatal(err)
			}
			if err := document.Retry.FallbackChains.Decode(&chains); err != nil {
				t.Fatal(err)
			}
			role, otherRole := "plan", "vision"
			fallbacks := []string{}
			if _, ok := roles["build"]; ok {
				role, otherRole = "build", "smol"
				fallbacks = []string{"anthropic/claude-sonnet-5-5"}
			}
			seen[role] = true
			wantRoles := map[string]string{role: "openai/gpt-5.2", otherRole: "anthropic/claude-sonnet-5-5", "judge": judge}
			wantChains := map[string][]string{role: fallbacks, "judge": {}}
			if !reflect.DeepEqual(roles, wantRoles) || !reflect.DeepEqual(chains, wantChains) {
				t.Errorf("%s answer's settings: modelRoles = %q, fallbackChains = %q; want %q and %q",
					role, roles, chains, wantRoles, wantChains)
			}
			assertSettingsKeyOrder(t, "modelRoles", document.ModelRoles, role, otherRole, "judge")
			assertSettingsKeyOrder(t, "retry.fallbackChains", document.Retry.FallbackChains, role, "judge")
		}
		if !seen["plan"] || !seen["build"] {
			t.Errorf("the overlapping settings identify roles %v; want plan and build", seen)
		}
		r.second.then(step{body: anthropicMessages.calls(standInUsage, firstReply)})
	}()
	if reply := testwait.Receive(t, "the plan answer's reply", replies[0]); reply.Fault != ProviderError || reply.Kind != NotAnswered || reply.Calls != 1 {
		t.Errorf("the plan answer = %+v; want provider_error after one call", reply)
	}
	if reply := testwait.Receive(t, "the build answer's reply", replies[1]); reply.Fault != "" || reply.Kind != Answered || reply.Calls != 2 || !strings.HasPrefix(reply.Text, "FIRST:") {
		t.Errorf("the build answer = %+v; want Sonnet's answer after two calls", reply)
	}
	if got := len(r.stand.requests()) - before; got != 2 {
		t.Errorf("the first stand-in got %d model requests; want each answer's refused call", got)
	}
	if got := len(r.second.requests()); got != 1 {
		t.Errorf("the second stand-in got %d model requests; want the build answer's call alone", got)
	}
}

func readAnswerSettings(t *testing.T, engine *Engine) []settingsDocument {
	t.Helper()
	files, err := os.ReadDir(engine.work)
	if err != nil {
		t.Fatal(err)
	}
	var documents []settingsDocument
	for _, file := range files {
		if filepath.Ext(file.Name()) != ".yml" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(engine.work, file.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var document settingsDocument
		if err := yaml.Unmarshal(raw, &document); err != nil {
			t.Fatal(err)
		}
		documents = append(documents, document)
	}
	return documents
}

func assertSettingsKeyOrder(t *testing.T, name string, mapping yaml.Node, want ...string) {
	t.Helper()
	var keys []string
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		keys = append(keys, mapping.Content[i].Value)
	}
	if mapping.Kind != yaml.MappingNode || !slices.Equal(keys, want) {
		t.Errorf("%s key order = %q; want %q", name, keys, want)
	}
}

func TestAMoveToAModelAnswersPricesDoesNotPriceIsNoPrice(t *testing.T) {
	t.Parallel()
	r := newRig(t, openaiResponses, withSecondProvider(anthropicMessages, nil))
	r.stand.then(refusal())
	r.second.then(step{body: anthropicMessages.calls(standInUsage, firstReply)})
	req := r.request()
	req.FallbackChains = parsedFallbackChains(t, fallbackChain, "{}")
	reply := r.answer(req)
	if reply.Fault != NoPrice || reply.Kind != NotAnswered || reply.Text != "" || reply.Calls != 2 ||
		!strings.Contains(reply.Detail, "model call 2 on anthropic/claude-sonnet-5-5, which answers.prices does not price") {
		t.Fatalf("reply = %+v; want the no_price fault naming anthropic/claude-sonnet-5-5 at the second model call, and nothing to post", reply)
	}
	session := r.answers.Prices["openai/gpt-5.2"]
	if cost := (1000*session.Input + 200*session.Output + 300*session.CacheRead) / 1e6; math.Abs(reply.CostUSD-cost) > 1e-12 {
		t.Errorf("cost = %v USD; want %v, the refused call's alone", reply.CostUSD, cost)
	}
}

func TestARefusedCallWithNoChainIsAProviderError(t *testing.T) {
	t.Parallel()
	r := newRig(t, openaiResponses, withSecondProvider(anthropicMessages, &secondPrice))
	before := len(r.stand.requests())
	r.stand.then(refusal())
	reply := r.answer(r.request())
	if reply.Fault != ProviderError || reply.Kind != NotAnswered || reply.Text != "" || reply.Calls != 1 {
		t.Fatalf("reply = %+v; want the provider_error fault after the one model call, and nothing to post", reply)
	}
	if got := len(r.stand.requests()) - before; got != 1 {
		t.Errorf("the first stand-in got %d model requests for the answer; want the refused one alone", got)
	}
	if got := len(r.second.requests()); got != 0 {
		t.Errorf("the second stand-in got %d model requests; want none", got)
	}
}

func assertSessionHoldsTheAnswer(t *testing.T, messages []omprpc.Message, question, ghOutput string) {
	t.Helper()
	calls := map[string]omprpc.Block{}
	results := map[string]omprpc.Message{}
	sawQuestion := false
	for _, message := range messages {
		switch message.Role {
		case omprpc.RoleUser:
			sawQuestion = sawQuestion || strings.Contains(message.Text(), question)
		case omprpc.RoleAssistant:
			for _, block := range message.Blocks() {
				if block.Type == omprpc.BlockToolCall {
					calls[callID(block.ID)] = block
				}
			}
		case omprpc.RoleToolResult:
			results[callID(message.ToolCallID)] = message
		}
	}
	if !sawQuestion {
		t.Errorf("the session holds no user message with the question")
	}
	if call, ok := calls[ghView.id]; !ok || call.Name != "gh" {
		t.Errorf("the session holds no gh call %s: %v", ghView.id, calls)
	}
	if result, ok := results[ghView.id]; !ok || result.IsError || !strings.Contains(result.Text(), ghOutput) {
		t.Errorf("the session's result of the gh call = %+v; want gh's output", result)
	}
	if call, ok := calls[firstReply.id]; !ok || call.Name != replyTool || !bytes.Contains(call.Arguments, []byte("FIRST:")) {
		t.Errorf("the session holds no first reply call: %v", calls)
	}
	for _, reply := range []toolUse{firstReply, secondReply} {
		if result, ok := results[reply.id]; ok && !result.IsError {
			t.Errorf("the session's result of reply %s = %+v; want it never run", reply.id, result)
		}
	}
}

func processesResuming(t *testing.T, session string) []int {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	entries = slices.CompactFunc(entries, func(a, b os.DirEntry) bool { return a.Name() == b.Name() })
	var found []int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		cmdline, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if err != nil {
			continue
		}
		words := strings.Split(string(cmdline), "\x00")
		if i := slices.Index(words, "--resume"); i >= 0 && i+1 < len(words) && words[i+1] == session {
			found = append(found, pid)
		}
	}
	return found
}

func callID(id string) string {
	call, _, _ := strings.Cut(id, "|")
	return call
}
