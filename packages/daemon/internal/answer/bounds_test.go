package answer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/omprpc"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestAnswerTimeBound gives the answer a short time bound and a stand-in slower than it: the engine's
// own timer aborts the answer at the bound, which ends the model call the stand-in holds, posts
// nothing from the model, returns the fault naming the bound, and ends the process.
func TestAnswerTimeBound(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
// runs and nothing is posted, with that call's tokens counted. Oh My Pi hands the gh call to the
// engine, which leaves it pending, and calls the model again only once every call of the turn has
// its result, so the stand-in gets no second request.
func TestAnswerLastCallThatCallsAToolAndStopsIsModelCalls(t *testing.T) {
	t.Parallel()
	r := newRig(t, anthropicMessages, withBounds(func(b *config.AnswerBounds) { b.ModelCalls = 1 }))
	before := len(r.stand.requests())
	r.stand.then(step{body: anthropicStream("end_turn", standInUsage, anthropicToolUse(ghView))})
	reply := r.answer(r.request())
	if reply.Fault != ModelCalls || reply.Text != "" || reply.Calls != 1 || !strings.Contains(reply.Detail, "called tools and no reply") {
		t.Fatalf("reply = %+v; want the model_calls fault at the one model call, which called tools and no reply", reply)
	}
	if want := anthropicCallUsage; reply.Usage != want {
		t.Errorf("reply's usage = %+v; want %+v, the one call's", reply.Usage, want)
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
// bound and every call's tokens counted; the gh calls before it ran, and the one the last call asked
// for did not. The engine leaves that last gh call pending, so Oh My Pi calls the model no further
// time, and the stand-in gets the bound's calls and no more.
func TestAnswerModelCallsBound(t *testing.T) {
	t.Parallel()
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
	var want Usage
	for range calls {
		want = want.plus(anthropicCallUsage)
	}
	if reply.Usage != want {
		t.Errorf("reply's usage = %+v; want %+v, the %d calls'", reply.Usage, want, calls)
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
// naming the output_tokens bound, after the one model call it counts (Reply.Calls), with nothing to
// post and the cut call's tokens counted, and no gh call ran. Oh My Pi answers a cut message's calls
// itself and hands none to the engine, so no host tool call holds it, and a second provider request
// may begin before the abort lands: the test holds the engine's own count of model calls, not the
// stand-in's count of requests. The later replies report no tokens, so the answer's tokens are the
// cut call's alone, whichever comes first.
func TestAnswerCutToolCallIsLength(t *testing.T) {
	t.Parallel()
	const calls = 3
	r := newRig(t, anthropicMessages, withBounds(func(b *config.AnswerBounds) { b.ModelCalls = calls }))
	r.stand.then(step{body: anthropicStream("max_tokens", standInUsage, anthropicToolUseCut(ghView))})
	for i := range calls {
		r.stand.then(step{body: anthropicMessages.calls(usage{}, toolUse{id: fmt.Sprintf("call_gh_%d", i), name: "gh", input: ghView.input})})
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
	if want := anthropicCallUsage; reply.Usage != want {
		t.Errorf("reply's usage = %+v; want %+v, the cut call's", reply.Usage, want)
	}
	if got := r.gh.made(); len(got) != 0 {
		t.Errorf("gh calls = %+v; want none: Oh My Pi runs no call of a cut message", got)
	}
}

// TestAnswerOutputBound reads the output limit of each model request an answer makes, on each API:
// every one carries the configured output_tokens bound, which the agents' own routes neither set
// nor send (theirs is 128000, and omitted).
func TestAnswerOutputBound(t *testing.T) {
	t.Parallel()
	const limit = 1234
	for _, api := range []apiCase{anthropicMessages, openaiResponses, openaiCompletions} {
		t.Run(api.api, func(t *testing.T) {
			t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	command := exec.CommandContext(testwait.Context(t), r.omp, "auth", "import", "-")
	command.Env, command.Dir, command.Stdin = p.env, p.dir, bytes.NewReader(credentials)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("omp auth import: %v: %s", err, output)
	}
}

// TestAnswerTokensAndCost reads an answer's tokens from the process's events, each model call's as
// the stand-in reported it, and its dollar cost at the configured price.
func TestAnswerTokensAndCost(t *testing.T) {
	t.Parallel()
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

// withReasoning has the routes give the rig's model reasoning, so a session at thinking level
// auto has its classifier pick each prompt's level (an Oh My Pi skips it for a model without).
func withReasoning() rigOption {
	return withRoutes(func(api apiCase, baseURL string) string {
		return strings.Replace(agentRoutes(api, baseURL), "reasoning: false", "reasoning: true", 1)
	})
}

// autoSession sets the agent's session to thinking level auto, under which its Oh My Pi calls the
// judge role's model before each prompt to pick the prompt's level.
func autoSession(r *rig) {
	r.resume(func(ctx context.Context, client *omprpc.Client) error {
		_, err := client.Call(ctx, "set_thinking_level", map[string]string{"level": omprpc.AutoThinking})
		return err
	})
}

// judgeAsked says whether a stand-in request is a call of the classifier's judge: its system
// prompt is the judgment question's.
func judgeAsked(request *captured) bool {
	return strings.Contains(string(request.body), "Only answer the judgment question.")
}

// TestAnAutoSessionCountsItsClassifiersCall answers a session at thinking level auto: before the
// prompt Oh My Pi calls the judge, the cheapest model answers.prices prices, here the stand-in's
// alone, and the answer adds that call's tokens to Usage and its cost at that model's price to
// CostUSD, while Calls counts the answer's own model call alone.
func TestAnAutoSessionCountsItsClassifiersCall(t *testing.T) {
	t.Parallel()
	r := newRig(t, anthropicMessages, withReasoning())
	autoSession(r)
	before := len(r.stand.requests())
	judged := usage{input: 700, output: 3, cacheRead: 40, cacheWrite: 20}
	r.stand.then(step{body: anthropicMessages.text("high", judged)}, step{body: anthropicMessages.calls(standInUsage, firstReply)})
	reply := r.answer(r.request())
	if reply.Kind != Answered || !strings.HasPrefix(reply.Text, "FIRST:") || reply.Calls != 1 {
		t.Fatalf("reply = %+v; want the first reply after one model call", reply)
	}
	requests := r.stand.requests()[before:]
	if len(requests) != 2 || !judgeAsked(requests[0]) || judgeAsked(requests[1]) {
		t.Fatalf("the stand-in got %d requests; want the judge's, then the answer's", len(requests))
	}
	want := Usage{InputTokens: 1700, OutputTokens: 203, CacheReadTokens: 340, CacheWriteTokens: 70}
	if reply.Usage != want {
		t.Errorf("usage = %+v; want %+v, the judge's call with the answer's", reply.Usage, want)
	}
	price := r.answers.Prices["anthropic/claude-sonnet-5-5"]
	cost := (1700*price.Input + 203*price.Output + 340*price.CacheRead + 70*price.CacheWrite) / 1e6
	if math.Abs(reply.CostUSD-cost) > 1e-12 {
		t.Errorf("cost = %v USD; want %v, both calls at answers.prices", reply.CostUSD, cost)
	}
}

// TestAnAutoSessionWhoseJudgeIsUnreachableAnswersAtAConcreteLevel prices a cheaper model on a
// provider whose endpoint refuses every connection, so the judge's first candidate is that model
// and its calls fail: the stand-in, which serves the session's model, the judge's last candidate,
// gets no call of the judge within the classifier's bound, the prompt runs at a concrete level,
// the answer replies, and it counts no call of the judge.
func TestAnAutoSessionWhoseJudgeIsUnreachableAnswersAtAConcreteLevel(t *testing.T) {
	t.Parallel()
	r := newRig(t, anthropicMessages, withReasoning(), func(r *rig) {
		endpoint := r.answers.Providers["anthropic"]
		endpoint.BaseURL = "http://127.0.0.1:9/elsewhere"
		r.answers.Providers["elsewhere"] = endpoint
		r.answers.Prices["elsewhere/other-model"] = config.AnswerPrice{Input: 0.1, Output: 0.4}
	})
	autoSession(r)
	before := len(r.stand.requests())
	r.stand.then(step{body: anthropicMessages.calls(standInUsage, firstReply)})
	reply := r.answer(r.request())
	if reply.Kind != Answered || !strings.HasPrefix(reply.Text, "FIRST:") || reply.Calls != 1 {
		t.Fatalf("reply = %+v; want the first reply after one model call", reply)
	}
	if requests := r.stand.requests()[before:]; len(requests) != 1 || judgeAsked(requests[0]) {
		t.Fatalf("the stand-in got %d requests; want the answer's alone", len(requests))
	}
	if want := usageOf(omprpc.Usage{Input: 1000, Output: 200, CacheRead: 300, CacheWrite: 50}); reply.Usage != want {
		t.Errorf("usage = %+v; want %+v, the answer's call alone", reply.Usage, want)
	}
}

// TestAProjectsJudgeDoesNotMoveTheAnswersJudge gives the agent's working copy, into which the
// answer's Oh My Pi resumes, a .omp/config.yml that names another judge: the engine's settings,
// loaded as the overlay, outrank it, so the judge stays the model answers.prices prices.
func TestAProjectsJudgeDoesNotMoveTheAnswersJudge(t *testing.T) {
	t.Parallel()
	r := newRig(t, anthropicMessages, withReasoning())
	autoSession(r)
	writeFile(t, filepath.Join(r.dir, "agent-work", ".omp", "config.yml"), "modelRoles:\n  judge: anthropic/claude-opus-5-5\n")
	before := len(r.stand.requests())
	r.stand.then(step{body: anthropicMessages.text("high", standInUsage)}, step{body: anthropicMessages.calls(standInUsage, firstReply)})
	reply := r.answer(r.request())
	if reply.Kind != Answered || !strings.HasPrefix(reply.Text, "FIRST:") {
		t.Fatalf("reply = %+v; want the first reply", reply)
	}
	requests := r.stand.requests()[before:]
	if len(requests) != 2 || !judgeAsked(requests[0]) {
		t.Fatalf("the stand-in got %d requests; want the judge's, then the answer's", len(requests))
	}
	var judge struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(requests[0].body, &judge); err != nil || judge.Model != "claude-sonnet-5-5" {
		t.Errorf("the judge's request named model %q (%v); want claude-sonnet-5-5, which answers.prices prices", judge.Model, err)
	}
}

// TestTheJudgesCallsCountSinceTheAnswerStarted reads the session's records of the classifier's
// calls (run.countJudge): one written before the answer started is another answer's or the
// agent's and counts nothing; one of the answer's on a priced model adds its tokens and its cost; one
// on a model answers.prices does not price adds its tokens and is NoPrice, as is one whose time
// does not read OmpFailed; any other entry counts nothing.
func TestTheJudgesCallsCountSinceTheAnswerStarted(t *testing.T) {
	started := time.Date(2026, 12, 2, 16, 0, 0, 0, time.UTC)
	at := func(d time.Duration) string { return started.Add(d).Format(time.RFC3339Nano) }
	judged := &omprpc.Usage{Input: 700, Output: 3, CacheRead: 40, CacheWrite: 20}
	call := func(when, model string) omprpc.Entry {
		return omprpc.Entry{Type: omprpc.EntryModelUsage, Timestamp: when, Purpose: omprpc.PurposeAutoThinking, Provider: "anthropic", Model: model, Usage: judged}
	}
	price := config.AnswerPrice{Input: 3, Output: 15, CacheRead: 0.3, CacheWrite: 3.75}
	cost := costOf(usageOf(*judged), price)
	for _, tc := range []struct {
		name    string
		entries []omprpc.Entry
		usage   Usage
		usd     float64
		fault   Fault
	}{
		{name: "an earlier call", entries: []omprpc.Entry{call(at(-time.Second), "claude-sonnet-5-5")}},
		{name: "the answer's call", entries: []omprpc.Entry{call(at(time.Second), "claude-sonnet-5-5")}, usage: usageOf(*judged), usd: cost},
		{name: "an unpriced model", entries: []omprpc.Entry{call(at(time.Second), "claude-opus-5-5")}, usage: usageOf(*judged), fault: NoPrice},
		{name: "a time that does not read", entries: []omprpc.Entry{call("yesterday", "claude-sonnet-5-5")}, fault: OmpFailed},
		{name: "other entries", entries: []omprpc.Entry{
			{Type: "message", Timestamp: at(time.Second)},
			{Type: omprpc.EntryModelUsage, Timestamp: at(time.Second), Purpose: "title", Provider: "anthropic", Model: "claude-sonnet-5-5", Usage: judged},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &run{e: &Engine{answers: config.Answers{Prices: map[string]config.AnswerPrice{"anthropic/claude-sonnet-5-5": price}}}, started: started}
			r.countJudge(tc.entries)
			if r.judgeUsage != tc.usage || math.Abs(r.judgeUSD-tc.usd) > 1e-12 || r.judgeFault.fault != tc.fault {
				t.Errorf("usage %+v, %v USD, fault %q; want %+v, %v USD, fault %q", r.judgeUsage, r.judgeUSD, r.judgeFault.fault, tc.usage, tc.usd, tc.fault)
			}
		})
	}
}

// TestEachModelCallIsPricedAtItsOwnModel feeds the engine's frame reader the message_start and
// message_end of model calls (run.handle): each call's tokens cost the answers.prices price of the
// model its own message names, the session's or the next model of a chain; a call that starts on a
// model answers.prices does not price ends the answer at its message_start, and a message_end that
// names such a model with tokens ends it there, each NoPrice with the tokens counted and no cost; a
// message_end of such a model with no tokens costs nothing and ends nothing.
func TestEachModelCallIsPricedAtItsOwnModel(t *testing.T) {
	session := config.AnswerPrice{Input: 3, Output: 15, CacheRead: 0.3, CacheWrite: 3.75}
	next := config.AnswerPrice{Input: 1, Output: 5, CacheRead: 0.1, CacheWrite: 1.25}
	start := func(model string) string {
		return `{"type":"message_start","message":{"role":"assistant","provider":"anthropic","model":"` + model + `","content":[]}}`
	}
	end := func(model string, input, output int) string {
		return fmt.Sprintf(`{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":%q,"stopReason":"stop","usage":{"input":%d,"output":%d},"content":[]}}`, model, input, output)
	}
	for _, tc := range []struct {
		name   string
		frames []string
		overAt int // the frame the answer ends at, -1 for none
		usage  Usage
		usd    float64
	}{
		{name: "a call on the session's model, then one on the next model", overAt: -1,
			frames: []string{start("claude-sonnet-5-5"), end("claude-sonnet-5-5", 1000, 100), start("claude-haiku-5-5"), end("claude-haiku-5-5", 2000, 300)},
			usage:  Usage{InputTokens: 3000, OutputTokens: 400}, usd: (1000*session.Input+100*session.Output)/1e6 + (2000*next.Input+300*next.Output)/1e6},
		{name: "a call that starts on an unpriced model", overAt: 0, frames: []string{start("claude-opus-5-5")}},
		{name: "a message_end that names an unpriced model", overAt: 1,
			frames: []string{start("claude-sonnet-5-5"), end("claude-opus-5-5", 1000, 100)}, usage: Usage{InputTokens: 1000, OutputTokens: 100}},
		{name: "an unpriced message_end with no tokens", overAt: -1, frames: []string{start("claude-sonnet-5-5"), end("claude-opus-5-5", 0, 0)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &run{e: &Engine{answers: config.Answers{
				Prices: map[string]config.AnswerPrice{"anthropic/claude-sonnet-5-5": session, "anthropic/claude-haiku-5-5": next},
				Bounds: config.AnswerBounds{ModelCalls: 5},
			}}}
			overAt := -1
			for i, raw := range tc.frames {
				var head struct {
					Type string `json:"type"`
				}
				if err := json.Unmarshal([]byte(raw), &head); err != nil {
					t.Fatalf("decode %s: %v", raw, err)
				}
				end, over := r.handle(omprpc.Frame{Type: head.Type, Raw: json.RawMessage(raw)})
				if !over {
					continue
				}
				if end.fault != NoPrice || !strings.Contains(end.detail, "anthropic/claude-opus-5-5, which answers.prices does not price") {
					t.Fatalf("frame %d ended the answer %+v; want the no_price fault naming anthropic/claude-opus-5-5", i, end)
				}
				overAt = i
				break
			}
			if overAt != tc.overAt || r.usage != tc.usage || math.Abs(r.modelUSD-tc.usd) > 1e-12 {
				t.Errorf("ended at frame %d, usage %+v, %v USD; want frame %d, %+v, %v USD", overAt, r.usage, r.modelUSD, tc.overAt, tc.usage, tc.usd)
			}
		})
	}
}

// TestTheLeafIsTheSessionsNewestEntry reads the agent's session through the pinned Oh My Pi, as the
// judge read does: the leaf read from the cursor of a one-message page (omprpc.Client.Leaf) is the
// id of the newest of the session's entries, and the entries written since that leaf are none, so
// a judge read since it reads only what the answer writes.
func TestTheLeafIsTheSessionsNewestEntry(t *testing.T) {
	t.Parallel()
	r := newRig(t, anthropicMessages)
	r.resume(func(ctx context.Context, client *omprpc.Client) error {
		leaf, err := client.Leaf(ctx)
		if err != nil {
			return err
		}
		all, err := client.Entries(ctx, "")
		if err != nil {
			return err
		}
		if len(all) == 0 || leaf != all[len(all)-1].ID {
			t.Errorf("leaf = %q; want the id of the newest of the session's %d entries", leaf, len(all))
		}
		since, err := client.Entries(ctx, leaf)
		if err != nil {
			return err
		}
		if len(since) != 0 {
			t.Errorf("entries since the leaf = %+v; want none", since)
		}
		return nil
	})
}

// TestAnswerUnmeteredReplyIsDropped answers on a stand-in that reports no tokens for any call: the
// reply cannot be priced, so it is dropped as unmetered and nothing is posted.
func TestAnswerUnmeteredReplyIsDropped(t *testing.T) {
	t.Parallel()
	r := newRig(t, anthropicMessages)
	r.stand.then(step{body: anthropicMessages.calls(usage{}, firstReply)})
	reply := r.answer(r.request())
	if reply.Fault != Unmetered || reply.Text != "" || reply.CostUSD != 0 {
		t.Fatalf("reply = %+v; want the unmetered fault and nothing to post", reply)
	}
}

// TestAnswerOnAConversationPastTheContextWindowIsAProviderError has the provider refuse the
// answer's prompt as longer than the model's context window, on a session whose first turn, well
// past the tokens Oh My Pi keeps when it compacts (compaction.keepRecentTokens), it could
// summarise: the engine has turned Oh My Pi's compaction off, so no model call summarises the
// conversation and nothing is written into the agent's session for it; with no larger model to move
// to, Oh My Pi tries the request once, and the answer ends at once with the provider's fault naming
// the refusal, which the loop passes to the controller with nothing of the model's posted.
func TestAnswerOnAConversationPastTheContextWindowIsAProviderError(t *testing.T) {
	t.Parallel()
	r := newRig(t, anthropicMessages, withAgentNote("Noted: the code word is plum. "+strings.Repeat("Plum is the word. ", 12000)))
	before := len(r.stand.requests())
	const tooLong = `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 250000 tokens > 200000 maximum"}}`
	for range 4 {
		r.stand.then(step{status: 400, body: tooLong})
	}
	start := time.Now()
	reply := r.answer(r.request())
	if reply.Fault != ProviderError || !strings.Contains(reply.Detail, "prompt is too long") || reply.Text != "" {
		t.Fatalf("reply = %+v; want the provider_error fault naming the refusal, and nothing to post", reply)
	}
	if requests := r.stand.requests()[before:]; len(requests) != 1 {
		t.Errorf("the stand-in got %d requests; want the one Oh My Pi does not try again", len(requests))
	}
	if took := time.Since(start); took > 30*time.Second {
		t.Errorf("the answer took %s; want it ended at the refusal", took)
	}
}
