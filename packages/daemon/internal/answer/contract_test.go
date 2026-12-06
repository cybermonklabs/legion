package answer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/omprpc"
)

// The gh call and the two replies every contract run's stand-in makes.
var (
	ghView      = toolUse{id: "call_gh_1", name: "gh", input: `{"args":["pr","view","7","--repo","acme/widgets"]}`}
	firstReply  = toolUse{id: "call_reply_1", name: "reply", input: `{"kind":"answered","text":"FIRST: the code word is plum, and acme/widgets#7 is open at 4f2a9c1.","needs":""}`}
	secondReply = toolUse{id: "call_reply_2", name: "reply", input: `{"kind":"answered","text":"SECOND: a reply that must never run.","needs":""}`}
)

// TestAnswerContractOnEachAPI runs the pinned Oh My Pi against a stand-in of each API INFRA's agents
// use. The engine resumes the agent's files-store session and sends one prompt holding the system
// prompt, the note of what changed on the issue and the question; it runs the gh call the stand-in
// asks for and returns its output, which the stand-in's next request holds; of the two replies the
// stand-in's next turn makes, it takes the first as the answer and never runs the second; and the
// process has ended. A new Oh My Pi process then reads the session through RPC, which holds the
// question, the gh call with its result, and the reply.
func TestAnswerContractOnEachAPI(t *testing.T) {
	for _, api := range []apiCase{anthropicMessages, openaiResponses, openaiCompletions} {
		t.Run(api.api, func(t *testing.T) {
			r := newRig(t, api)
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

// TestAnswerReplyOutOfFormIsAnErrorResult has the stand-in reply out of the form (an answered reply
// with no text) and then in it: the engine answers the first as an error result naming the rule it
// broke, which the stand-in's next request holds, and takes the second.
func TestAnswerReplyOutOfFormIsAnErrorResult(t *testing.T) {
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

// TestAnswerReplyOutOfFormOnTheLastCallIsMalformed gives the answer a model_calls bound of 1 and a
// stand-in whose one reply call breaks a rule a JSON schema could state: a kind the form has not,
// and no kind. Oh My Pi checks none of the form (replySchema) and hands each call to the engine,
// which ends the answer as Malformed on that one model call, naming the rule the reply broke, with
// nothing to post and that call's tokens counted; the engine leaves the call pending, and Oh My Pi
// calls the model again only once every call of the turn has its result, so the stand-in gets no
// second request.
func TestAnswerReplyOutOfFormOnTheLastCallIsMalformed(t *testing.T) {
	for _, tc := range []struct {
		name, input, rule string
	}{
		{name: "a kind the form has not", input: `{"kind":"maybe","text":"Perhaps.","needs":""}`, rule: `the reply's kind "maybe" is none of the form's`},
		{name: "no kind", input: `{"text":"Perhaps.","needs":""}`, rule: "the reply has no kind or no text"},
	} {
		t.Run(tc.name, func(t *testing.T) {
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

// TestAnswerReplyOhMyPiRefusesOnTheLastCallIsMalformed gives the answer a model_calls bound of 1 and
// a stand-in whose one reply call's arguments are no JSON (stop reason tool_use). Oh My Pi refuses
// that call itself, whatever the schema, and never hands it to the engine (host_tool_call); the
// engine reads the refusal (run.refusedReply) and ends the answer as Malformed with Oh My Pi's
// refusal, after the one model call it counts, with nothing to post. Oh My Pi holds no host tool
// call then, so it can start a second model request before the engine's abort lands: the test reads
// no count of the stand-in's requests. The stand-in answers such a request with no tokens, so the
// answer's tokens are the refused call's alone, whichever comes first.
func TestAnswerReplyOhMyPiRefusesOnTheLastCallIsMalformed(t *testing.T) {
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

// TestAnswerProviderFailureAfterAReplyCallOnTheLastCall gives the answer a model_calls bound of 1
// and a stand-in whose one model call fails. Oh My Pi runs no call of a failed model call and hands
// none to the engine: where the stream fails after a complete reply call in form, it answers the
// reply call itself as not run, with an error result it marks as its own (omprpc.Details), which is
// no refusal of the reply (run.refusedReply). On the last allowed model call the answer ends at the
// failed call's message_end with the provider's fault, ProviderError, on Anthropic Messages and on
// OpenAI Responses alike, after the one model call it counts, with nothing to post and the failed
// call's tokens counted. An error Oh My Pi holds transient, such as Anthropic's
// overloaded_error partway through a stream, it tries again by itself, and that request can reach
// the stand-in before the engine's abort lands: the test reads no count of the stand-in's
// requests. The stand-in answers such a request with no tokens, so the answer's tokens are the
// failed call's alone, whichever comes first.
func TestAnswerProviderFailureAfterAReplyCallOnTheLastCall(t *testing.T) {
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

// TestAReplyIsHeldUntilItsTurnsOtherCallsHaveTheirResults feeds the engine's frame reader the frames
// Oh My Pi writes for a turn whose model call asks for a gh call and two replies at once, as Oh My
// Pi starts every call of a turn together. The first reply in form is taken, but the answer is not
// over while the turn's gh call has not ended: a reply that says a write was made does not reach
// the asker while that write is still running, or before Oh My Pi has handed it over, and the
// second reply is left pending, never taken. The gh call's result message, which Oh My Pi writes
// only in the order of the turn's calls, does not end the hold; its tool_execution_end, which Oh
// My Pi writes as the call ends, also for a call whose arguments it refused itself, ends the answer
// with the first reply.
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

// TestAReplyBeforeAnotherCallOfItsTurnEndsOnceThatCallEnds runs the pinned Oh My Pi on a model call
// whose message holds the reply in form first and a gh call after it. Oh My Pi writes the gh call's
// result message only after the reply's, which the engine leaves pending, so the answer waits on
// the gh call's end instead: the gh call runs, and the answer ends with the reply after that one
// model call, long before its time bound.
func TestAReplyBeforeAnotherCallOfItsTurnEndsOnceThatCallEnds(t *testing.T) {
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

// TestAnswerWithoutAReplyInFormPostsNothing ends runs with no reply in form: one whose replies are
// all out of form (Malformed), and one with no reply call at all, only text (NoReply). Each run
// returns its fault with Kind NotAnswered and no text of the model's.
func TestAnswerWithoutAReplyInFormPostsNothing(t *testing.T) {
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
			r := newRig(t, anthropicMessages)
			r.stand.then(tc.steps(anthropicMessages)...)
			reply := r.answer(r.request())
			if reply.Fault != tc.fault || reply.Kind != NotAnswered || reply.Text != "" || reply.Needs != "" {
				t.Fatalf("reply = %+v; want the %s fault and nothing to post", reply, tc.fault)
			}
		})
	}
}

// refusal is the first stand-in's answer to the answer's first model call: an OpenAI Responses
// stream that fails with OpenAI's refusal of content it flags for cybersecurity risk, after it
// reported standInUsage, so the refused call has tokens to price. Oh My Pi tries no such call
// again, and holds every route whose model its catalog places in OpenAI's family, or in no family
// it knows, unused for the rest of the hour, its default; the answer goes on on the next model of
// its chain that is open.
func refusal() step {
	return step{body: responsesStreamFailed(openaiResponses.model, standInUsage, `{"code":"cyber_policy","message":"This content was flagged for possible cybersecurity risk. If this seems wrong, try rephrasing your request."}`)}
}

// fallbackChain is the asking agent's chain that a fallback test's request carries, and nothing
// else gives the answer: from the session's model, the first stand-in's openai/gpt-5.2, to the
// second stand-in's anthropic/claude-sonnet-5-5. The catalog places claude-sonnet-5-5 in
// Anthropic's family, so the refusal leaves its route open; a second OpenAI model would leave the
// answer no model to go on on.
var fallbackChain = fmt.Sprintf(`{%q:[%q]}`, openaiResponses.provider+"/"+openaiResponses.model, anthropicMessages.provider+"/"+anthropicMessages.model)

// secondPrice is the second stand-in's model's price in answers.prices, below the session model's
// (newRig's), so a call priced at the other model's price costs another sum.
var secondPrice = config.AnswerPrice{Input: 1, Output: 5, CacheWrite: 1.25, CacheRead: 0.1}

// TestARefusedCallMovesTheAnswerToTheNextModelOfItsChain gives the answer, through its request
// alone, the chain from the session's model to a second provider's model at a price of its own,
// and a model_calls bound of 2. The first stand-in refuses the answer's first model call; Oh My Pi
// moves the answer to the second provider's model, whose stand-in replies in form. The answer
// counts both calls against the bound, sends the first stand-in no second request, and prices each
// call at its own model's price: the refused call's tokens at the session model's, the reply's at
// the second model's.
func TestARefusedCallMovesTheAnswerToTheNextModelOfItsChain(t *testing.T) {
	r := newRig(t, openaiResponses, withSecondProvider(anthropicMessages, &secondPrice), withBounds(func(b *config.AnswerBounds) { b.ModelCalls = 2 }))
	before := len(r.stand.requests())
	r.stand.then(refusal())
	r.second.then(step{body: anthropicMessages.calls(standInUsage, firstReply)})
	req := r.request()
	req.FallbackChains = parsedFallbackChains(t, fallbackChain, nil)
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

// TestFallbackChainKeyOrderDecidesTiedModelSelection runs the pinned Oh My Pi with both orders of
// two model-selector keys. Oh My Pi's parseRetryFallbackSelector trims selector whitespace, so a
// plain key and one with a leading space match the session's model at exactly the same priority.
// Each key names a different Anthropic model to follow the refused OpenAI call. The model request
// that reaches the second provider must name the first key's model, even in reverse sorted order.
func TestFallbackChainKeyOrderDecidesTiedModelSelection(t *testing.T) {
	const plain = `"openai/gpt-5.2":["anthropic/claude-haiku-5-5"]`
	const spaced = `" openai/gpt-5.2":["anthropic/claude-sonnet-5-5"]`
	for _, tc := range []struct {
		name, chains, model string
	}{
		{name: "plain before spaced", chains: "{" + plain + "," + spaced + "}", model: "claude-haiku-5-5"},
		{name: "spaced before plain", chains: "{" + spaced + "," + plain + "}", model: "claude-sonnet-5-5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			req.FallbackChains = parsedFallbackChains(t, tc.chains, nil)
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

// TestARoleKeyedChainReachesTheAnswerThroughTheRequestsRoleAssignment gives the answer, through its
// request alone, a chain keyed by the model role vision, to a second provider's model at a price of
// its own, and the asking agent's assignment of vision, the session's model openai/gpt-5.2, with a
// model_calls bound of 2. The agent's working copy, which Oh My Pi resumes the session into and
// reads as its project, holds nothing, so no project's modelRoles assign vision: Oh My Pi matches
// the session's model to vision's chain only through the assignment the engine writes from the
// request into the answer's own settings. The first stand-in refuses the answer's first model
// call, and Oh My Pi moves the answer to the second provider's model, whose stand-in replies in
// form, after two model calls. Without the assignment the refused call ends the answer
// (ProviderError) after one.
func TestARoleKeyedChainReachesTheAnswerThroughTheRequestsRoleAssignment(t *testing.T) {
	r := newRig(t, openaiResponses, withSecondProvider(anthropicMessages, &secondPrice), withBounds(func(b *config.AnswerBounds) { b.ModelCalls = 2 }))
	work := filepath.Join(r.dir, "agent-work") // The working directory agentSession gave the session.
	if entries, err := os.ReadDir(work); err != nil || len(entries) != 0 {
		t.Fatalf("the agent's working copy %s holds %v (%v); want it empty, with no project settings to assign vision", work, entries, err)
	}
	before := len(r.stand.requests())
	r.stand.then(refusal())
	r.second.then(step{body: anthropicMessages.calls(standInUsage, firstReply)})
	session := openaiResponses.provider + "/" + openaiResponses.model
	req := r.request()
	req.FallbackChains = parsedFallbackChains(t, fmt.Sprintf(`{"vision":[%q]}`, anthropicMessages.provider+"/"+anthropicMessages.model),
		map[string]string{"vision": session})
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

// TestAnAnswerAssignedTheDefaultRoleStartsOnTheSessionsModel gives the answer, through its request,
// a chain under default and the asking agent's assignment of default: the second provider's
// anthropic/claude-sonnet-5-5, which the engine's routes and answers.prices hold. The engine writes
// that assignment into the answer's own settings, and Oh My Pi still resumes the session on the
// model the session recorded, taking modelRoles.default only where it restores none
// (createAgentSession in sdk.ts at the pin): the answer's one model call reaches the first
// stand-in, for the session's own openai/gpt-5.2, which replies in form, and the second stand-in
// gets none.
func TestAnAnswerAssignedTheDefaultRoleStartsOnTheSessionsModel(t *testing.T) {
	r := newRig(t, openaiResponses, withSecondProvider(anthropicMessages, &secondPrice))
	before := len(r.stand.requests())
	r.stand.then(step{body: openaiResponses.calls(standInUsage, firstReply)})
	session := openaiResponses.provider + "/" + openaiResponses.model
	req := r.request()
	req.FallbackChains = parsedFallbackChains(t, fmt.Sprintf(`{"default":[%q]}`, session),
		map[string]string{"default": anthropicMessages.provider + "/" + anthropicMessages.model})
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

// TestAMoveToAModelAnswersPricesDoesNotPriceIsNoPrice gives the answer, through its request alone,
// the chain from the session's model to a second provider's model that answers.prices does not
// price. The first stand-in refuses the answer's first model call, and Oh My Pi starts the second
// on that model: the engine ends the answer at that call's message_start with NoPrice, after two
// model calls, with nothing to post. Its cost is the refused call's alone: the tokens Oh My Pi
// reports of the unpriced call before its answer to the abort, if any, add none.
func TestAMoveToAModelAnswersPricesDoesNotPriceIsNoPrice(t *testing.T) {
	r := newRig(t, openaiResponses, withSecondProvider(anthropicMessages, nil))
	r.stand.then(refusal())
	r.second.then(step{body: anthropicMessages.calls(standInUsage, firstReply)})
	req := r.request()
	req.FallbackChains = parsedFallbackChains(t, fallbackChain, nil)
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

// TestARefusedCallWithNoChainIsAProviderError gives the answer no chain, with a second provider
// routed and priced: the first stand-in refuses the answer's first model call, the answer has no
// model to move to, and it ends with ProviderError after that one call, with nothing to post and
// nothing asked of the second stand-in.
func TestARefusedCallWithNoChainIsAProviderError(t *testing.T) {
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

// assertSessionHoldsTheAnswer checks the agent's session as a new Oh My Pi reads it: the question
// as a user message, the gh call and its result, the first reply's call, and no reply call with a
// result that says it ran: the abort that ends the answer withdrew both.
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

// processesResuming are the processes whose command line resumes session.
func processesResuming(t *testing.T, session string) []int {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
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

// callID is a tool call's id as the stand-in gave it: Oh My Pi keeps an OpenAI Responses call as
// `<call id>|<item id>`.
func callID(id string) string {
	call, _, _ := strings.Cut(id, "|")
	return call
}
