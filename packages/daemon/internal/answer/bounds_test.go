package answer

import (
	"fmt"
	"math"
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
