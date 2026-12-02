package answer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
)

// TestAnswerTimeBound gives the answer a short time bound and a stand-in slower than it: the engine's
// own timer aborts the answer at the bound, which ends the model call the stand-in holds, posts
// nothing from the model, returns the fault naming the bound, and ends the process.
func TestAnswerTimeBound(t *testing.T) {
	const bound = 8 * time.Second
	r := newRig(t, anthropicMessages, withBounds(func(b *config.AnswerBounds) { b.Answer = bound }))
	before := len(r.stand.requests())
	r.stand.then(step{delay: 45 * time.Second, body: anthropicMessages.calls(standInUsage, firstReply)})
	start := time.Now()
	reply := r.answer(r.request())
	took := time.Since(start)
	if reply.Fault != AnswerSeconds || reply.Text != "" || !strings.Contains(reply.Detail, bound.String()) {
		t.Fatalf("reply = %+v; want the answer_seconds fault naming %s, and nothing to post", reply, bound)
	}
	if took < bound || took > bound+10*time.Second {
		t.Errorf("the answer took %s; want it ended at its %s bound", took, bound)
	}
	requests := r.stand.requests()[before:]
	if len(requests) != 1 || requests[0].abandoned.IsZero() {
		t.Fatalf("the stand-in's model call was not given up: %d requests", len(requests))
	}
	if gaveUp := requests[0].abandoned.Sub(start); gaveUp < bound || gaveUp > bound+5*time.Second {
		t.Errorf("the model call was given up %s into the answer; want at its %s bound", gaveUp, bound)
	}
	if running := processesResuming(t, r.session); len(running) > 0 {
		t.Errorf("Oh My Pi processes still resume the session after the answer: %v", running)
	}
}

// TestAnswerCountsTheTokensOfTheCallItsBoundCut gives a stand-in that opens its model call, with
// its input tokens in its message_start, and then stalls past a short time bound. The engine aborts
// the answer at the bound, and Oh My Pi writes the aborted call's message_end, with the tokens it
// used so far, before its answer to the abort: the answer counts that one model call and its
// tokens and their cost, so what an answer cut off by its bound spent reaches the day's spend.
func TestAnswerCountsTheTokensOfTheCallItsBoundCut(t *testing.T) {
	const bound = 6 * time.Second
	r := newRig(t, anthropicMessages, withBounds(func(b *config.AnswerBounds) { b.Answer = bound }))
	r.stand.then(step{opening: anthropicMessageStart(standInUsage), delay: 45 * time.Second, body: anthropicMessages.calls(standInUsage, firstReply)})
	reply := r.answer(r.request())
	if reply.Fault != AnswerSeconds || reply.Text != "" || reply.Calls != 1 {
		t.Fatalf("reply = %+v; want the answer_seconds fault after the one model call, and nothing to post", reply)
	}
	if reply.Usage.InputTokens != int64(standInUsage.input) || reply.CostUSD <= 0 {
		t.Errorf("reply's usage = %+v, cost %v; want the %d input tokens the cut call's message_start reported, at a cost above zero", reply.Usage, reply.CostUSD, standInUsage.input)
	}
}

// TestAnswerLastCallThatCallsAToolAndStopsIsModelCalls gives the answer a model_calls bound of 1
// and a stand-in whose one model call asks for a gh call and ends with Anthropic's end_turn, which
// Oh My Pi reads as stop reason stop and whose calls it runs all the same: the answer ends as
// model_calls at that call's message_end, as for a call that ends with tool_use, so no gh call
// runs, Oh My Pi calls the model no second time, and nothing is posted.
func TestAnswerLastCallThatCallsAToolAndStopsIsModelCalls(t *testing.T) {
	r := newRig(t, anthropicMessages, withBounds(func(b *config.AnswerBounds) { b.ModelCalls = 1 }))
	before := len(r.stand.requests())
	r.stand.then(step{body: anthropicStream("end_turn", standInUsage, anthropicToolUse(ghView))})
	reply := r.answer(r.request())
	if reply.Fault != ModelCalls || reply.Text != "" || reply.Calls != 1 || !strings.Contains(reply.Detail, "called tools and no reply") {
		t.Fatalf("reply = %+v; want the model_calls fault at the one model call, which called tools and no reply", reply)
	}
	if got := len(r.stand.requests()) - before; got != 1 {
		t.Errorf("the stand-in got %d model requests for the answer; want the one", got)
	}
	if calls := r.gh.made(); len(calls) != 0 {
		t.Errorf("gh calls = %+v; want none", calls)
	}
}

// TestAnswerModelCallsBound gives a stand-in that asks for a gh call on every model call: the engine
// ends the answer after the last call the model_calls bound allows, with the fault naming that
// bound; the gh calls before it ran, and the one the last call asked for did not.
func TestAnswerModelCallsBound(t *testing.T) {
	const calls = 3
	r := newRig(t, anthropicMessages, withBounds(func(b *config.AnswerBounds) { b.ModelCalls = calls }))
	before := len(r.stand.requests())
	for i := range calls + 2 {
		r.stand.then(step{body: anthropicMessages.calls(standInUsage, toolUse{id: fmt.Sprintf("call_gh_%d", i), name: "gh", input: `{"args":["pr","view","7","--repo","acme/widgets"]}`})})
	}
	reply := r.answer(r.request())
	if reply.Fault != ModelCalls || reply.Text != "" || reply.Calls != calls || !strings.Contains(reply.Detail, "model_calls") {
		t.Fatalf("reply = %+v; want the model_calls fault after %d calls, and nothing to post", reply, calls)
	}
	if got := len(r.stand.requests()) - before; got != calls {
		t.Errorf("the stand-in got %d model requests for the answer; want %d", got, calls)
	}
	if got := r.gh.made(); len(got) != calls-1 || got[len(got)-1].Seq != calls-1 || got[len(got)-1].N != calls-1 {
		t.Errorf("gh calls = %+v; want the %d before the last model call, numbered 1 to %d", got, calls-1, calls-1)
	}
	if running := processesResuming(t, r.session); len(running) > 0 {
		t.Errorf("Oh My Pi processes still resume the session after the answer: %v", running)
	}
}

// TestAnswerCutToolCallIsLength gives the answer a model_calls bound of 3 and a stand-in whose first
// reply is a gh call cut at the output bound (stop reason max_tokens), and whose later replies would
// call gh on every model call. The engine ends the answer at that call's message_end, as Length
// naming the output_tokens bound, after the one model call it counts (Reply.Calls), and no gh call
// ran. Oh My Pi answers a cut message's calls itself and hands none to the engine, so no host tool
// call holds it, and a second provider request may begin before the abort lands: the test holds
// the engine's own count of model calls, not the stand-in's count of requests.
func TestAnswerCutToolCallIsLength(t *testing.T) {
	const calls = 3
	r := newRig(t, anthropicMessages, withBounds(func(b *config.AnswerBounds) { b.ModelCalls = calls }))
	r.stand.then(step{body: anthropicStream("max_tokens", standInUsage, anthropicToolUseCut(ghView))})
	for i := range calls {
		r.stand.then(step{body: anthropicMessages.calls(standInUsage, toolUse{id: fmt.Sprintf("call_gh_%d", i), name: "gh", input: ghView.input})})
	}
	reply := r.answer(r.request())
	if bound := fmt.Sprintf("output_tokens bound of %d", r.answers.Bounds.OutputTokens); reply.Fault != Length || !strings.Contains(reply.Detail, bound) {
		t.Fatalf("reply = %+v; want the length fault naming the %s", reply, bound)
	}
	if reply.Calls != 1 {
		t.Errorf("the answer counted %d model calls; want the one cut at the output bound", reply.Calls)
	}
	if reply.Kind != NotAnswered || reply.Text != "" {
		t.Errorf("reply = %+v; want nothing of the model's to post", reply)
	}
	if got := r.gh.made(); len(got) != 0 {
		t.Errorf("gh calls = %+v; want none: Oh My Pi runs no call of a cut message", got)
	}
}

// TestAnswerOutputBound reads the output limit of each model request an answer makes, on each API:
// every one carries the configured output_tokens bound, which the agents' own routes neither set
// nor send (theirs is 128000, and omitted).
func TestAnswerOutputBound(t *testing.T) {
	const limit = 1234
	for _, api := range []apiCase{anthropicMessages, openaiResponses, openaiCompletions} {
		t.Run(api.api, func(t *testing.T) {
			r := newRig(t, api, withBounds(func(b *config.AnswerBounds) { b.OutputTokens = limit }))
			before := len(r.stand.requests())
			r.stand.then(step{body: api.calls(standInUsage, ghView)}, step{body: api.calls(standInUsage, firstReply)})
			if reply := r.answer(r.request()); reply.Fault != "" {
				t.Fatalf("reply = %+v", reply)
			}
			requests := r.stand.requests()[before:]
			if len(requests) != 2 {
				t.Fatalf("the stand-in got %d model requests for the answer; want 2", len(requests))
			}
			for i, request := range requests {
				if got := outputLimit(t, api, request.body); got != limit {
					t.Errorf("request %d's output limit = %d; want the output_tokens bound %d", i+1, got, limit)
				}
			}
		})
	}
}

// builtInRoutes is a routes file whose api provider names its endpoint, API and key and neither
// lists nor overrides a model, so Oh My Pi serves its own built-in models of that provider there,
// each at Oh My Pi's own output limit.
func builtInRoutes(api apiCase, baseURL string) string {
	return "providers:\n" +
		"  " + api.provider + ":\n" +
		"    baseUrl: " + baseURL + "\n" +
		"    api: " + api.api + "\n" +
		"    apiKey: agents-own-key\n"
}

// TestAnswerOutputBoundOnABuiltInModel answers on a session whose model, anthropic/claude-sonnet-5-5,
// the engine's routes file does not list (builtInRoutes): Oh My Pi serves it as one of its built-in
// models, whose own output limit is 128000. answers.prices prices it, so the engine's routes give it
// the output_tokens bound (routes): the answer makes its model calls and returns the stand-in's
// reply, each model request carries the bound, and Oh My Pi resumes the session with the bound as
// its model's output limit.
func TestAnswerOutputBoundOnABuiltInModel(t *testing.T) {
	const limit = 1234
	api := anthropicMessages
	r := newRig(t, api, withBounds(func(b *config.AnswerBounds) { b.OutputTokens = limit }), withRoutes(builtInRoutes))
	before := len(r.stand.requests())
	r.stand.then(step{body: api.calls(standInUsage, ghView)}, step{body: api.calls(standInUsage, firstReply)})
	if reply := r.answer(r.request()); reply.Fault != "" || reply.Kind != Answered || !strings.HasPrefix(reply.Text, "FIRST:") {
		t.Errorf("reply = %+v; want the stand-in's reply", reply)
	}
	requests := r.stand.requests()[before:]
	if len(requests) != 2 {
		t.Errorf("the stand-in got %d model requests for the answer; want 2", len(requests))
	}
	for i, request := range requests {
		if got := outputLimit(t, api, request.body); got != limit {
			t.Errorf("request %d's output limit = %d; want the output_tokens bound %d", i+1, got, limit)
		}
	}
	if model := r.readState().Model; model == nil || model.Provider != api.provider || model.ID != api.model || model.MaxTokens != limit {
		t.Errorf("Oh My Pi resumes the session on the model %+v; want %s/%s with the output_tokens bound %d as its output limit", model, api.provider, api.model, limit)
	}
}

// TestAnswerOnAnUnpricedBuiltInModelIsNoPrice answers on a session whose model,
// anthropic/claude-sonnet-5-5, the engine's routes file does not list (builtInRoutes), while
// answers.prices prices another model of the same provider alone: the routes give the session's
// model no override, so it keeps Oh My Pi's own output limit, and checkModel reads the price before
// the output limit, so the answer ends NoPrice, naming the model, with nothing to post and no
// model call.
func TestAnswerOnAnUnpricedBuiltInModelIsNoPrice(t *testing.T) {
	api := anthropicMessages
	r := newRig(t, api, withRoutes(builtInRoutes), withProviders([]string{api.provider}, api.provider+"/claude-haiku-4-5"))
	before := len(r.stand.requests())
	r.stand.then(step{body: api.calls(standInUsage, firstReply)})
	reply := r.answer(r.request())
	if reply.Fault != NoPrice || reply.Kind != NotAnswered || reply.Text != "" || !strings.Contains(reply.Detail, api.provider+"/"+api.model) {
		t.Errorf("reply = %+v; want the no_price fault naming %s/%s, and nothing to post", reply, api.provider, api.model)
	}
	if got := len(r.stand.requests()) - before; got != 0 {
		t.Errorf("the stand-in got %d model requests for the answer; want none", got)
	}
	if model := r.readState().Model; model == nil || model.Provider != api.provider || model.ID != api.model || model.MaxTokens == r.answers.Bounds.OutputTokens {
		t.Errorf("Oh My Pi resumes the session on the model %+v; want %s/%s at Oh My Pi's own output limit, not the output_tokens bound %d", model, api.provider, api.model, r.answers.Bounds.OutputTokens)
	}
}

// TestAnswerOnAProviderAnswersDoesNotNameIsNoProvider answers on a session whose model,
// anthropic/claude-sonnet-5-5, is on a provider answers.providers does not name: it names only the
// agents' routes file's elsewhere provider, and answers.prices prices only that provider's model,
// while the engine's Oh My Pi holds a key of its own for anthropic (storeKey), so it serves the
// session's model as one of its built-in models with no route of the engine's. checkModel reads the
// provider first, so the answer ends NoProvider, saying answers.providers does not name the model's
// provider, with nothing to post and no model call by the answer's own count of them (Reply.Calls,
// which run.handle counts from each assistant message_start Oh My Pi sends): the engine's routes
// (Engine.routes) keep the elsewhere provider alone, at the stand-in's base URL, so a call on the
// session's model goes to anthropic's own endpoint, and the stand-in's requests do not show it.
func TestAnswerOnAProviderAnswersDoesNotNameIsNoProvider(t *testing.T) {
	api := anthropicMessages
	r := newRig(t, api, withProviders([]string{"elsewhere"}, "elsewhere/other-model"))
	r.storeKey(api.provider, "stored-key-7c1e")
	reply := r.answer(r.request())
	if reply.Fault != NoProvider || reply.Kind != NotAnswered || reply.Text != "" ||
		!strings.Contains(reply.Detail, api.provider+"/"+api.model+" is on a provider answers.providers does not name") {
		t.Errorf("reply = %+v; want the no_provider fault saying answers.providers does not name %s/%s's provider, and nothing to post", reply, api.provider, api.model)
	}
	if reply.Calls != 0 {
		t.Errorf("the answer made %d model calls; want none", reply.Calls)
	}
}

// storeKey stores key as provider's API key in the engine's Oh My Pi's own credential store, as
// `omp auth import` stores the credentials it is handed, run in the environment the engine's Oh My
// Pi runs in (Engine.process), so every answer's process reads it. With it Oh My Pi serves the
// provider's built-in models whatever the engine's routes hold.
func (r *rig) storeKey(provider, key string) {
	t := r.t
	t.Helper()
	credentials, err := json.Marshal(map[string]any{"version": 1, "credentials": []any{
		map[string]any{"provider": provider, "credential": map[string]any{"type": "api_key", "key": key}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	p := r.engine.process(r.request(), t.TempDir())
	command := exec.Command(r.omp, "auth", "import", "-")
	command.Env, command.Dir, command.Stdin = p.env, p.dir, bytes.NewReader(credentials)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("omp auth import: %v: %s", err, output)
	}
}

// TestAnswerTokensAndCost reads an answer's tokens from the process's events, each model call's as
// the stand-in reported it, and its dollar cost at the configured price.
func TestAnswerTokensAndCost(t *testing.T) {
	r := newRig(t, anthropicMessages)
	first := usage{input: 1200, output: 340, cacheRead: 5000, cacheWrite: 700}
	second := usage{input: 90, output: 60, cacheRead: 5600, cacheWrite: 0}
	r.stand.then(step{body: anthropicMessages.calls(first, ghView)}, step{body: anthropicMessages.calls(second, firstReply)})
	reply := r.answer(r.request())
	if reply.Fault != "" {
		t.Fatalf("reply = %+v", reply)
	}
	want := Usage{InputTokens: 1290, OutputTokens: 400, CacheReadTokens: 10600, CacheWriteTokens: 700}
	if reply.Usage != want || reply.Calls != 2 || reply.Model != "anthropic/claude-sonnet-5-5" {
		t.Errorf("usage = %+v over %d calls on %s; want %+v over 2 on anthropic/claude-sonnet-5-5", reply.Usage, reply.Calls, reply.Model, want)
	}
	price := r.answers.Prices["anthropic/claude-sonnet-5-5"]
	cost := (1290*price.Input + 400*price.Output + 10600*price.CacheRead + 700*price.CacheWrite) / 1e6
	if math.Abs(reply.CostUSD-cost) > 1e-12 {
		t.Errorf("cost = %v USD; want %v at answers.prices", reply.CostUSD, cost)
	}
}

// TestAnswerUnmeteredReplyIsDropped answers on a stand-in that reports no tokens for any call: the
// reply cannot be priced, so it is dropped as unmetered and nothing is posted.
func TestAnswerUnmeteredReplyIsDropped(t *testing.T) {
	r := newRig(t, anthropicMessages)
	r.stand.then(step{body: anthropicMessages.calls(usage{}, firstReply)})
	reply := r.answer(r.request())
	if reply.Fault != Unmetered || reply.Text != "" || reply.CostUSD != 0 {
		t.Fatalf("reply = %+v; want the unmetered fault and nothing to post", reply)
	}
}
