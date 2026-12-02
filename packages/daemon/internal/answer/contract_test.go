package answer

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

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
// nothing to post; the call left pending, Oh My Pi starts no second model call.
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
// refusal, with nothing to post. Oh My Pi holds no host tool call then, so whether it starts a
// second model call before the abort reaches it is not the engine's to hold, and the test does not
// read it.
func TestAnswerReplyOhMyPiRefusesOnTheLastCallIsMalformed(t *testing.T) {
	const refusal = `Oh My Pi refused the reply call on the answer's last allowed model call: Validation failed for tool "reply": Tool call arguments are not valid JSON.`
	r := newRig(t, anthropicMessages, withBounds(func(b *config.AnswerBounds) { b.ModelCalls = 1 }))
	r.stand.then(step{body: anthropicStream("tool_use", standInUsage, anthropicToolUseCut(firstReply))})
	reply := r.answer(r.request())
	if reply.Fault != Malformed || reply.Kind != NotAnswered || reply.Text != "" || !strings.HasPrefix(reply.Detail, refusal) {
		t.Fatalf("reply = %+v; want the malformed fault with Oh My Pi's refusal %q, and nothing to post", reply, refusal)
	}
}

// TestAnswerProviderFailureAfterAReplyCallOnTheLastCall gives the answer a model_calls bound of 1
// and a stand-in whose one model call streams a complete reply call in form and then fails the
// stream. Oh My Pi runs no call of a failed model call and hands none to the engine: it answers the
// reply call itself as not run, with an error result it marks as its own (omprpc.Details), which is
// no refusal of the reply (run.refusedReply), and then ends the prompt with the stream's error. The
// answer ends with the provider's fault the prompt's result carries, ProviderError, or CyberPolicy
// where the error carries OpenAI's cyber_policy code, with nothing to post, and the stand-in gets no
// second request.
func TestAnswerProviderFailureAfterAReplyCallOnTheLastCall(t *testing.T) {
	const stopped = "The stand-in stopped this response partway."
	const flagged = "This content was flagged for possible cybersecurity risk."
	for _, tc := range []struct {
		name   string
		api    apiCase
		body   string
		fault  Fault
		detail string
	}{
		{name: "a provider error", api: anthropicMessages, fault: ProviderError, detail: stopped,
			body: anthropicStreamFailed(`{"type":"invalid_request_error","message":`+quote(stopped)+`}`, standInUsage, anthropicToolUse(firstReply))},
		{name: "OpenAI's cyber policy", api: openaiResponses, fault: CyberPolicy, detail: flagged,
			body: responsesStreamFailed(openaiResponses.model, standInUsage, `{"code":"cyber_policy","message":`+quote(flagged)+`}`, responsesFunctionCall("fc_0", firstReply))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, tc.api, withBounds(func(b *config.AnswerBounds) { b.ModelCalls = 1 }))
			before := len(r.stand.requests())
			r.stand.then(step{body: tc.body})
			reply := r.answer(r.request())
			if reply.Fault != tc.fault || reply.Kind != NotAnswered || reply.Text != "" || reply.Calls != 1 || !strings.Contains(reply.Detail, tc.detail) {
				t.Fatalf("reply = %+v; want the %s fault naming %q after the one model call, and nothing to post", reply, tc.fault, tc.detail)
			}
			if got := len(r.stand.requests()) - before; got != 1 {
				t.Errorf("the stand-in got %d model requests for the answer; want the one whose stream failed, never sent again", got)
			}
		})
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

// TestAnswerCyberPolicyRefusal has an OpenAI Responses stand-in refuse the request under OpenAI's
// cyber policy: the prompt's result carries the cyber_policy code, which the engine returns as the
// fault the loop's session hold reads, with nothing to post.
func TestAnswerCyberPolicyRefusal(t *testing.T) {
	r := newRig(t, openaiResponses)
	before := len(r.stand.requests())
	r.stand.then(step{status: 400, body: `{"error":{"message":"This content was flagged for possible cybersecurity risk.","type":"invalid_request_error","code":"cyber_policy","param":null}}`})
	reply := r.answer(r.request())
	if reply.Fault != CyberPolicy || reply.Text != "" {
		t.Fatalf("reply = %+v; want the cyber_policy fault and nothing to post", reply)
	}
	if got := len(r.stand.requests()) - before; got != 1 {
		t.Errorf("the stand-in got %d model requests; want the one it refused, never sent again", got)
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
