package agentloop

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	aisdk "github.com/grafana/ai-sdk"
	"github.com/grafana/ai-sdk/output"
	"github.com/grafana/ai-sdk/provider"
	openaicompatible "github.com/grafana/ai-sdk/providers/openai-compatible"
	"github.com/grafana/ai-sdk/schema"

	"github.com/sjawhar/envoy/internal/clock"
)

// placeholderKey is the key the openai-chat client is built with, as the SDKs of the other
// protocols build theirs (agentloop/anthropicsdk, agentloop/responsessdk); the run's transport
// puts the token it reads for the attempt in its place on every request.
const placeholderKey = "read-per-call"

// Run makes one run of the loop. Every outcome of the request is a Result: the model's reply,
// or a Fault saying why the run ended short of one, each with every step that finished and what
// those steps spent. The error is for a request the loop cannot run at all, for the caller's
// context ending, and for a callback that returned an error; the Result then still carries what
// the calls made so far produced and cost. A reply Request.Check refuses is asked for again
// inside the same run and the same bounds, at most Request.AskAgain times (doc.go, "Asking
// again"); a call whose reply the provider cut for length is made again, without that reply, at
// most Request.CallAgainWhenCut times (doc.go, "A reply cut for length"); and a reply out of form
// on a call that carried no schema is dropped, and the run's next call is its last (doc.go, "The
// structured reply").
func Run(ctx context.Context, req Request) (Result, error) {
	if err := req.validate(); err != nil {
		return Result{}, err
	}
	c, err := newCaller(callSpec{
		model: req.Model, system: req.System, history: req.History, input: req.Input,
		noCache: req.NoCache, final: req.Final, outputTokens: req.Bounds.OutputTokens, time: req.Bounds.Time,
		streamLimit: req.StreamLimit, replyLimit: req.ReplyLimit,
		onText: req.OnText, onPartial: req.OnPartial, onStep: req.OnStep, onWait: req.OnWait,
		log: req.Log, clock: req.Clock, base: req.base,
	})
	if err != nil {
		return Result{}, err
	}
	r := &run{
		caller: c, req: req, bound: req.Bounds.Calls,
		indexes: make(map[string]int, len(req.Tools)), next: req.FirstToolIndex + 1,
		unforced: refusesForcedToolUse(c.kind, req.Model.ID),
	}
	opts := slices.Concat(c.opts, []aisdk.StreamOption{aisdk.WithPrepareStep(r.prepareStep)})
	set, err := r.toolSet()
	if err != nil {
		return Result{}, err
	}
	if len(set) > 0 {
		opts = append(opts, aisdk.WithTools(set))
	}

	runCtx, cancel := c.clock.WithTimeout(ctx, req.Bounds.Time)
	defer cancel()
	c.cancel = cancel
	messages := c.messages
	for {
		stream := r.ask(runCtx, opts, messages)
		result := r.result()
		// Every return below hands back the steps the run finished, a fault's among them, so
		// each is given its call's own output items before the run decides whether to return.
		r.native(result.Steps)
		end, err := c.ended(ctx, runCtx, stream, len(result.Steps) > r.before, "run", req.Bounds.Time)
		result.Fault, result.Detail, result.Status, result.RetryAfter = end.fault, end.detail, end.status, end.retryAfter
		if err != nil {
			return result, err
		}
		if end.fault == "" {
			r.finish(&result, stream)
		}
		cutAgain, outOfForm := r.callAgain(runCtx, result), r.outOfForm(runCtx, result)
		if cutAgain || outOfForm {
			// The run goes on from the messages the dropped call was sent: the ones this ask
			// was given and every message its calls before the dropped one produced. The
			// SDK's response messages end with the dropped call's own, which the stream's
			// last response holds, so none of its reply goes back to the model.
			produced := stream.ResponseMessages()
			messages = slices.Concat(messages, produced[:len(produced)-len(stream.Response().Messages)])
			r.dropped()
			if outOfForm {
				// The next call is the run's last, so it offers no tool and carries the
				// schema and Request.LastCall.
				r.bound = r.before + 1
			} else {
				r.cut++
			}
			continue
		}
		refusal, again := r.refusal(runCtx, result)
		if !again {
			return result, nil
		}
		// The run goes on from its own messages: the ones this ask was given, every
		// message its calls produced as the SDK carries a step's turn to the next call,
		// the refused reply among them, and the check's sentence answering that reply.
		messages = slices.Concat(messages, stream.ResponseMessages(), []provider.Message{provider.UserText(refusal)})
		r.askedAgain(refusal)
	}
}

// ask makes the model calls of one ask, the run's first, one after Request.Check refused a
// reply, or one after a dropped call: a stream of the messages the run holds so far, stopped at
// the model calls the run has left, read to its end.
func (r *run) ask(ctx context.Context, opts []aisdk.StreamOption, messages []provider.Message) *aisdk.StreamTextResult {
	stream := aisdk.StreamText(ctx, r.model, slices.Concat([]aisdk.StreamOption{
		aisdk.WithModelMessages(messages...),
		aisdk.WithStopWhen(aisdk.StepCountIs(r.bound - r.before)),
	}, opts)...)
	r.drain(stream)
	return stream
}

// callAgain is whether the run makes its last model call again: it does where the provider cut
// that call's reply for length, the request makes a cut call again and has a call again left,
// and the run has a model call and time left. A run that does not call again ends on the cut
// reply's FaultLength.
func (r *run) callAgain(ctx context.Context, result Result) bool {
	return result.Fault == FaultLength && r.cut < r.req.CallAgainWhenCut &&
		len(result.Steps) < r.bound && ctx.Err() == nil
}

// outOfForm is whether the run drops its last step, a reply that is no Final object on a call
// that carried no schema, and makes its next call its last (doc.go, "The structured reply"): the
// reply ended the run on FaultMalformed, on the Messages API, the run offers tools, and the call
// was not its last, so it offered them and the transport sent it with no schema (withoutFormat);
// and the run has time left. A call that is not the run's last leaves the run a model call; the
// last, whose tool choice prepareStep sets to none, carries the schema, so a run drops such a
// reply once at most, and a reply out of form on a call that carried the schema ends the run on
// its FaultMalformed.
func (r *run) outOfForm(ctx context.Context, result Result) bool {
	return result.Fault == FaultMalformed && anthropicKind(r.kind) && len(r.req.Tools) > 0 &&
		len(result.Steps) < r.bound && ctx.Err() == nil
}

// askedAgain records the sentence the run sends after its last step's reply on that step, and
// starts the next ask's count of calls after every call the run has made.
func (r *run) askedAgain(refusal string) {
	r.mu.Lock()
	r.steps[len(r.steps)-1].AskedAgain = refusal
	r.before = len(r.steps)
	r.mu.Unlock()
	r.asked++
}

// dropped marks the run's last step as a call none of whose reply goes back to the model, a cut
// call the run makes again or a reply out of form, and starts the next ask's count of calls
// after every call the run has made, the dropped one included. Where the dropped call was the
// first of an ask that answers a CallOneOf refusal, the call made again answers that refusal
// still, so it keeps the tools the refusal named.
func (r *run) dropped() {
	r.mu.Lock()
	r.steps[len(r.steps)-1].Dropped = true
	if len(r.steps)-r.before > 1 {
		r.required, r.oneOf = nil, ""
	}
	r.before = len(r.steps)
	r.mu.Unlock()
}

// validate is whether the request is one the loop can run at all: it has its bounds, an
// endpoint that reads a token, a model, the SDK its protocol runs on registered in this binary
// (sdkLinked), a Final object for any Check to read, and tools that are each named, run
// something and are named once.
func (req Request) validate() error {
	if req.Bounds.Time <= 0 || req.Bounds.Calls <= 0 || req.Bounds.OutputTokens <= 0 {
		return errors.New("agentloop: the request has no time, call or output token bound")
	}
	if err := callable(req.Model); err != nil {
		return err
	}
	if req.Check != nil && req.Final == nil {
		return errors.New("agentloop: the request checks a final object it does not ask for")
	}
	named := make(map[string]bool, len(req.Tools))
	for _, t := range req.Tools {
		if err := rememberToolName(named, t.Name, "registered"); err != nil {
			return err
		}
		if t.Run == nil {
			return fmt.Errorf("agentloop: tool %s runs nothing", t.Name)
		}
	}
	return nil
}

// callable is whether a Run or a Call can call the model at all: it names a model, its endpoint
// reads a token, and the SDK its protocol runs on is registered in this binary (sdkLinked).
func callable(model Model) error {
	if err := model.validate(); err != nil {
		return err
	}
	if kind := model.Endpoint.Kind; !sdkLinked(kind) {
		return fmt.Errorf("agentloop: this binary links no SDK for the %s protocol: a binary that runs it imports github.com/sjawhar/envoy/agentloop/protocols, which registers it", kind)
	}
	return nil
}

// languageModel is the model a Run or a Call calls and the provider options that call carries,
// for the protocol the model's endpoint speaks: the endpoint's base URL, the caller's own HTTP
// client, which puts the token on every request, and the vendor client's own retries off, so the
// only retry is the transport's. anthropic-messages, azure-anthropic and openai-responses are
// built by the SDK the binary registered (sdks.go), which callable has found. A protocol neither
// serves is a request it cannot make.
func languageModel(m Model, client *http.Client, compactionTrigger bool) (provider.LanguageModel, provider.ProviderOption, error) {
	endpoint := m.Endpoint
	switch endpoint.Kind {
	case AnthropicMessages:
		sdk := anthropicSDK()
		return sdk.Model(endpoint.BaseURL, m.ID, client), sdk.Options(m.Effort), nil
	case OpenAIResponses:
		sdk := responsesSDK()
		return sdk.Model(endpoint.BaseURL, m.ID, client), sdk.Options(openaiEffort(m.Effort), compactionTrigger), nil
	case OpenAIChat:
		// The caller's own transport puts the token on every request and adds the
		// endpoint's query parameters, so the client is given neither headers nor query
		// parameters of its own: on this protocol the transport is the only thing that
		// authorizes a call. (On azure-anthropic the provider's own credential
		// middleware sets the first attempt's header, and the transport reads the token
		// and sets the bearer only for the resend after a 401.)
		// WithIncludeUsage asks the stream for its token counts, and
		// WithStructuredOutputs lets a Final reply's schema ride as
		// response_format.json_schema rather than being downgraded to a bare json_object.
		model := openaicompatible.New(m.ID,
			openaicompatible.WithBaseURL(endpoint.BaseURL), openaicompatible.WithAPIKey(placeholderKey),
			openaicompatible.WithHTTPClient(client), openaicompatible.WithIncludeUsage(true),
			openaicompatible.WithStructuredOutputs(true))
		return model, chatOptions(m.Effort), nil
	case AzureAnthropic:
		// The deployment name is given only where it differs from the model id.
		deployment := endpoint.Deployment
		if deployment == "" {
			deployment = m.ID
		}
		sdk := anthropicSDK()
		model, err := sdk.AzureModel(endpoint.BaseURL, m.ID, deployment, endpoint.Token, client)
		if err != nil {
			return nil, nil, fmt.Errorf("agentloop: the %s endpoint: %w", endpoint.Kind, err)
		}
		return model, sdk.Options(m.Effort), nil
	default:
		return nil, nil, fmt.Errorf("agentloop: the loop makes no run on the %s protocol", endpoint.Kind)
	}
}

// finalOutput is a request's Final as the SDK's output: the schema is held to the strict
// structured-output subset both providers enforce (strict.go), the last reply is validated
// against it and read back as the object itself, and its snapshots as it streams are parsed
// within finalPartials' bounds, each tagged with its call. A schema outside that subset, or one
// the SDK refuses, is a request the loop cannot run: no model call is made. The check runs here,
// before the first call, because the SDK sends a schema on as it is written and a provider that
// cannot compile a constraint drops it silently. Each Run and each Call builds its own, since
// finalPartials keeps the state of the reply it is reading.
func finalOutput(final json.RawMessage) (*finalPartials, error) {
	if err := strictFinal(final); err != nil {
		return nil, fmt.Errorf("agentloop: the request's final schema: %w", err)
	}
	s, err := schema.SchemaFromJSON(final)
	if err != nil {
		return nil, fmt.Errorf("agentloop: the request's final schema: %w", err)
	}
	out, err := output.Object[json.RawMessage](s)
	if err != nil {
		return nil, fmt.Errorf("agentloop: the request's final schema: %w", err)
	}
	return &finalPartials{Output: out}, nil
}

// callSpec is what a Run and a Call each make their model calls of: the model, the conversation,
// the schema the reply is read against, the bounds of one call, the callbacks that hear of the
// stream, and the plumbing. A Call leaves onPartial and onStep nil, sets single to keep
// Anthropic's content blocks (Step.Native), and sets places if it has tool changes to place.
type callSpec struct {
	model          Model
	system         string
	history, input []Message
	noCache        bool
	final          json.RawMessage
	outputTokens   int
	time           time.Duration
	streamLimit    int64
	replyLimit     int
	onText         func(delta string) error
	onPartial      func(call int, snapshot json.RawMessage) error
	onStep         func(Step) error
	onWait         func(until time.Time)
	log            *slog.Logger
	clock          Clock
	base           http.RoundTripper
	single         bool
	places         bool
	compact        *CompactRequest
}

// caller is what one Run or one Call holds across the stream of its model calls: what it calls
// them through, and what it reads back off the stream.
type caller struct {
	kind Kind
	// raw is whether the stream's raw provider chunks are read; single marks a Call.
	raw, single bool
	// transport carries every model call, model is what they call, and opts are the stream
	// options every one of them carries. messages are the request's history and input converted
	// for the protocol, the history's cache marks placed, and history is how many of them the
	// history converted to; afterHistory finds where they end in a step's messages, and the
	// marks a step moves are the ones after them. at is the index in messages of each message of
	// the history followed by the input, -1 for one that converted to no part, which is where a
	// Call places its tool changes, and nil for a caller that places none (callSpec.places).
	// clock is what every wait runs on.
	transport *modelTransport
	model     provider.LanguageModel
	opts      []aisdk.StreamOption
	messages  []provider.Message
	history   int
	at        []int
	clock     Clock
	// price, replyLimit and the callbacks are the spec's.
	price      Price
	replyLimit int
	onText     func(delta string) error
	onPartial  func(call int, snapshot json.RawMessage) error
	onStep     func(Step) error
	// calls are the raw provider chunks of each model call the stream started, in order, and
	// hold as much of them as the protocol reads back. Only drain writes them, part by
	// part as the stream carries them, and only what reads the stream once drain has returned
	// reads them: the two run one after the other in the calling goroutine, so the mutex
	// below does not cover them. A step's chunks go on the stream before that step's
	// OnStepFinish is called, but drain need not have read them by then, which is why
	// stepFinished reads none of this.
	calls []rawCall
	// cancel ends the caller's own context, which is how a callback's error stops the stream.
	cancel context.CancelFunc
	// final is the Final object's output, nil where the request asks for none: a Run's
	// prepareStep tells it each model call the SDK makes (finalPartials.begin), on the goroutine
	// the SDK parses the reply on.
	final *finalPartials

	mu sync.Mutex
	// steps are the model calls that finished, in order; text and reason are the last of
	// them's reply and finish reason; failed is the first error a callback returned.
	steps  []Step
	text   string
	reason provider.FinishReason
	failed error

	// replied is the bytes of the reply the model call in flight has built, which only drain
	// counts; replyOverLimit is set once a call's reply passed the reply limit, which ends the
	// stream.
	replied        int
	replyOverLimit atomic.Bool
}

// newCaller is what a Run or a Call makes its model calls through, for spec, whose model callable
// has found: the conversation converted for the protocol, with the history's cache marks unless
// spec turns them off; the transport, on spec's clock, whose end is spec's time from now; the
// model the protocol's SDK builds over the transport's client; and the stream options every call
// carries. A conversation the protocol cannot take, an endpoint its SDK cannot build a model
// for, and a Final schema outside the strict subset are a request the caller cannot make: no
// model call is made.
func newCaller(spec callSpec) (*caller, error) {
	kind := spec.model.Endpoint.Kind
	var compaction []json.RawMessage
	history, historyAt, err := toProvider(spec.history, kind, spec.places, &compaction)
	if err != nil {
		return nil, fmt.Errorf("agentloop: the request's history: %w", err)
	}
	input, inputAt, err := toProvider(spec.input, kind, spec.places, &compaction)
	if err != nil {
		return nil, fmt.Errorf("agentloop: the request's input: %w", err)
	}
	messages := append(history, input...)
	var at []int
	if spec.places {
		for i, p := range inputAt {
			if p >= 0 {
				inputAt[i] = p + len(history)
			}
		}
		at = append(historyAt, inputAt...)
	}

	// Every wait is on one clock: the time bound, which the caller arms, and the transport's one
	// retry, whose pause runs on it and which reads the time left from end on it.
	clk := cmp.Or[Clock](spec.clock, clock.Real())
	transport := newModelTransport(spec.model.Endpoint, spec.final, spec.log, clk, clk.Now().Add(spec.time))
	if spec.base != nil {
		transport.base = spec.base
	}
	transport.deployment, transport.streamLimit = deploymentOf(spec.model), spec.streamLimit
	if anthropicKind(kind) {
		transport.compact, transport.compactionBlocks = spec.compact, compaction
	}
	model, options, err := languageModel(spec.model, transport.client(), spec.compact != nil)
	if err != nil {
		return nil, err
	}
	if !spec.noCache {
		switch {
		case anthropicKind(kind):
			markAnthropicHistory(messages, len(history))
		case kind == OpenAIResponses:
			markOpenAIHistory(messages, len(history))
		}
	}

	raw := readsRawChunks(kind) || spec.single && anthropicKind(kind)
	c := &caller{
		kind: kind, raw: raw, single: spec.single,
		transport: transport, model: model, messages: messages, history: len(history), clock: clk,
		at:    at,
		price: spec.model.Price, replyLimit: spec.replyLimit,
		onText: spec.onText, onPartial: spec.onPartial, onStep: spec.onStep,
	}
	// The transport tells OnWait of a wait on a 429 on a goroutine of the SDK's own, under the
	// recover every callback is called under.
	if spec.onWait != nil {
		transport.onWait = func(until time.Time) {
			c.callback("OnWait", func() error {
				spec.onWait(until)
				return nil
			})
		}
	}
	c.opts = []aisdk.StreamOption{
		aisdk.WithProviderOptions(options),
		aisdk.WithMaxRetries(0),
		aisdk.OnStepFinish(c.stepFinished),
	}
	if spec.outputTokens > 0 {
		c.opts = append(c.opts, aisdk.WithMaxOutputTokens(spec.outputTokens))
	}
	if c.raw {
		c.opts = append(c.opts, aisdk.WithIncludeRawChunks())
	}
	if spec.system != "" {
		c.opts = append(c.opts, aisdk.WithSystem(spec.system))
	}
	if spec.final != nil {
		final, err := finalOutput(spec.final)
		if err != nil {
			return nil, err
		}
		final.limit, final.over = spec.replyLimit, c.pastReplyLimit
		c.opts = append(c.opts, aisdk.WithOutput(final))
		c.final = final
	}
	return c, nil
}

// run is one Run's state across its model calls, over the caller it makes them through.
type run struct {
	*caller
	req Request

	// before is how many model calls the run made before its current ask, which prepareStep
	// adds to a step's own number, counted from the ask's first, to find the run's last
	// call; asked is how many times the run has asked again, and cut how many times it has
	// made a cut call again. bound is how many model calls the run may make: Bounds.Calls,
	// until a dropped reply out of form makes the next call the last (outOfForm). All four
	// change only between two asks, before the stream that reads them starts.
	before, asked, cut, bound int
	// required is the tools the first call of the ask that answers a CallOneOf refusal must
	// call one of, of those the request offers, and oneOf that refusal's sentence: set by
	// refusal between two asks, like the counts above, cleared by dropped unless the dropped
	// call was the one answering the refusal, and read by prepareStep. unforced is whether the
	// model answers a forced tool choice with a 400 (refusesForcedToolUse), so that call offers
	// those tools with an auto choice and the run asks again where its reply calls none of them.
	required []string
	oneOf    string
	unforced bool

	// order runs a step's tool calls one at a time, in the order the model asked for them.
	order callOrder

	// numbering guards the tool call indexes: indexes is the index each call's id took
	// when the model asked for it, and next is the index the next call takes.
	numbering sync.Mutex
	indexes   map[string]int
	next      int
}

// readsRawChunks is whether a protocol's reply is read back out of the provider's own chunks,
// which the caller then asks the stream for: openai-responses for each call's output items, and
// openai-chat for a refusal. A Call also reads the raw chunks of an Anthropic stream.
func readsRawChunks(kind Kind) bool {
	return kind == OpenAIResponses || kind == OpenAIChat
}

// rawCall is what one model call's raw provider chunks held of what its protocol reads back:
// the output items an openai-responses stream reported done, each byte for byte as the event
// carried it; the content blocks an anthropic-messages or azure-anthropic stream carried, built
// from its events as they came, and the first error building them met, unread; and the refusal an
// openai-chat stream carried, pieced together as the model wrote it.
type rawCall struct {
	items   []json.RawMessage
	content AnthropicContent
	unread  error
	refusal []byte
}

// native is the call's own output items: an openai-responses call's items, an Anthropic call's
// content blocks, and none of an openai-chat call.
func (c rawCall) native() []json.RawMessage {
	if c.content != nil {
		return c.content.Blocks()
	}
	return c.items
}

// drain reads both of the caller's streams to their end, which the SDK needs for the stream to
// finish at all: the Final object's snapshots in a goroutine, each given to OnPartial with the
// model call whose reply it is, which it carries on that stream (finalPartials), and the stream's
// own parts here. Each is read to the end whether or not the caller takes it, and after a
// callback has failed. The parts a protocol reads its reply back out of are kept as they go by,
// because the stream is the only place they are said. Each call's prose, reasoning and tool
// arguments are counted as they go by, and a call whose reply passes the reply limit ends the
// stream.
func (c *caller) drain(stream *aisdk.StreamTextResult) {
	partials := make(chan struct{})
	go func() {
		defer close(partials)
		for tagged := range stream.PartialOutputStream() {
			if c.onPartial == nil || c.failure() != nil {
				continue
			}
			call, snapshot := untag(tagged)
			c.callback("OnPartial", func() error { return c.onPartial(call, snapshot) })
		}
	}()
	var compactionText map[string]bool
	for part := range stream.FullStream() {
		switch part := part.(type) {
		case aisdk.StreamStartStep:
			var call rawCall
			if c.single && anthropicKind(c.kind) {
				call.content = anthropicSDK().Content()
			}
			c.calls = append(c.calls, call)
			c.replied = 0
		case aisdk.StreamRaw:
			c.readRaw(part.RawValue)
		case aisdk.StreamReasoningDelta:
			c.reply(len(part.Text))
		case aisdk.StreamToolInputDelta:
			c.reply(len(part.Delta))
		case aisdk.StreamTextStart:
			if c.single && anthropicKind(c.kind) && isCompactionJSON(part.ProviderMetadata["anthropic"]) {
				if compactionText == nil {
					compactionText = make(map[string]bool)
				}
				compactionText[part.ID] = true
			}
		case aisdk.StreamTextEnd:
			delete(compactionText, part.ID)
		case aisdk.StreamTextDelta:
			c.reply(len(part.Text))
			if c.onText == nil || c.failure() != nil || compactionText[part.ID] {
				continue
			}
			c.callback("OnText", func() error { return c.onText(part.Text) })
		}
	}
	<-partials
}

// reply counts bytes more of the reply of the model call in flight, and ends the stream once they
// pass the reply limit.
func (c *caller) reply(bytes int) {
	c.replied += bytes
	if c.replyLimit > 0 && c.replied > c.replyLimit {
		c.pastReplyLimit()
	}
}

// pastReplyLimit ends the stream because a call's reply passed the reply limit, once, whichever
// of drain, a Final reply's own measure (finalPartials) or stepFinished learned it first.
func (c *caller) pastReplyLimit() {
	if !c.replyOverLimit.Swap(true) {
		c.cancel()
	}
}

// callback calls one of the caller's stream callbacks, which call wraps: an error it returns ends
// the stream, and so does a panic, recovered here, logged with its stack and returned as an error
// naming it. The SDK calls OnStep on a goroutine of its own, where a panic would end the process.
func (c *caller) callback(name string, call func() error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.Error("agentloop: a callback panicked", "callback", name, "panic", recovered, "stack", string(debug.Stack()))
			c.fail(fmt.Errorf("agentloop: the %s callback panicked: %v", name, recovered))
		}
	}()
	if err := call(); err != nil {
		c.fail(err)
	}
}

// readRaw reads one raw provider chunk of the model call the stream is in into that call's own
// chunks: an openai-responses event that reported an output item done carries that item, an
// Anthropic event carries the start, a delta or the end of a content block, and an openai-chat
// chunk carries a piece of a refusal, in the choice's streamed delta or on the whole message a
// gateway answers a stream request with. A chunk the provider could not read back as JSON arrives
// empty, and holds nothing either way.
func (c *caller) readRaw(raw json.RawMessage) {
	if len(c.calls) == 0 || len(raw) == 0 {
		return
	}
	call := &c.calls[len(c.calls)-1]
	switch {
	case call.content != nil:
		if err := call.content.Add(raw); err != nil && call.unread == nil {
			call.unread = err
		}
	case c.kind == OpenAIResponses:
		var event struct {
			Type string          `json:"type"`
			Item json.RawMessage `json:"item"`
		}
		if json.Unmarshal(raw, &event) == nil && event.Type == "response.output_item.done" {
			call.items = append(call.items, event.Item)
		}
	case c.kind == OpenAIChat:
		var chunk struct {
			Choices []struct {
				Delta struct {
					Refusal string `json:"refusal"`
				} `json:"delta"`
				Message struct {
					Refusal string `json:"refusal"`
				} `json:"message"`
			} `json:"choices"`
		}
		if json.Unmarshal(raw, &chunk) != nil {
			return
		}
		for _, choice := range chunk.Choices {
			call.refusal = append(append(call.refusal, choice.Delta.Refusal...), choice.Message.Refusal...)
		}
	}
}

// fail keeps the first error a callback returned and ends the stream; failure is that error.
func (c *caller) fail(err error) {
	c.mu.Lock()
	if c.failed == nil {
		c.failed = err
	}
	c.mu.Unlock()
	c.cancel()
}

func (c *caller) failure() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.failed
}

// prepareStep forgets the tool calls the step before announced and never ran (callOrder), offers
// no tool on the last call of the whole run, the last Bounds.Calls allows or the one after a
// dropped reply out of form, so that call must answer, and on the kinds Anthropic serves, where
// the run places cache marks, moves the newest message's mark: the history keeps
// the marks Run put in it, because the step takes a mark off no message of the history, the
// newest message gets one, and the one an earlier step put on its newest message is taken off
// (the SDK carries a step's message overrides into later steps; Anthropic allows four marks,
// which is this one and the three markAnthropicHistory places). Where the request's Input is
// empty, the first call's newest message is the history's own last message, which keeps the
// history's mark for the whole run. An ask after Request.Check refused a reply starts from the
// run's own messages, which carry the history's marks and no other, so its newest message, the
// check's sentence, takes the fourth. A call after a dropped one, a cut call made again or the
// call after a reply out of form, starts from the messages the dropped call was sent, so its
// newest message is the dropped call's and takes the mark the dropped call put there. The SDK
// calls it in the stream's goroutine before each model call, once every tool of the step before
// has returned; an ask's first call comes once the stream of the ask before has ended.
//
// The last call also carries Request.LastCall, after every other message and after the mark:
// that call is the run's last, so nothing re-sends the sentence, a mark on it would pay for a
// cache write nothing reads, and without one the call's marks and its cached prefix are the ones
// it would have without the sentence. No later step takes the override on, and no Step holds it:
// the SDK builds a step's response messages from the step's own output.
//
// The first call of the ask that answers a CallOneOf refusal (refusal), where it is not the run's
// last, requires one of the tools that refusal named: one tool by its name, with every tool still
// offered, so the call's prompt begins as the call before it did and the provider's cache serves
// it; several by offering those tools alone and requiring a call of any. A model that answers a
// forced choice with a 400 (run.unforced) is offered those tools alone with an auto choice, and
// refusal holds it to the rule: a reply of that call that calls none of them is asked again with
// the same sentence. No other call is changed by it, a later call of the same ask included.
//
// It also starts the Final object's read of the call's reply (finalPartials.begin), so each
// snapshot of that reply carries the call's number, counted from the run's first call as
// Result.Steps counts them.
func (r *run) prepareStep(state aisdk.PrepareStepState) (*aisdk.PrepareStepResult, error) {
	r.order.forget()
	if r.final != nil {
		r.final.begin(r.before + state.StepNumber)
	}
	result := &aisdk.PrepareStepResult{}
	last := r.before+state.StepNumber == r.bound-1
	answering := state.StepNumber == 0 && len(r.required) > 0
	switch {
	case last:
		result.ToolChoice = &provider.ToolChoice{Type: provider.ToolChoiceNone}
	case answering && r.unforced:
		result.ActiveTools = r.required
		result.ToolChoice = &provider.ToolChoice{Type: provider.ToolChoiceAuto}
	case answering && len(r.required) == 1:
		result.ToolChoice = &provider.ToolChoice{Type: provider.ToolChoiceTool, ToolName: r.required[0]}
	case answering && len(r.required) > 1:
		result.ActiveTools = r.required
		result.ToolChoice = &provider.ToolChoice{Type: provider.ToolChoiceRequired}
	}
	messages := state.Messages
	if r.marksNewest(r.req.NoCache, messages) {
		messages = slices.Clone(messages)
		sdk := anthropicSDK()
		for i := afterHistory(messages, r.history); i < len(messages); i++ {
			if sdk.IsCacheMark(messages[i].ProviderOptions["anthropic"]) {
				options := maps.Clone(messages[i].ProviderOptions)
				delete(options, "anthropic")
				messages[i].ProviderOptions = options
			}
		}
		markCache(messages, len(messages)-1)
		result.Messages = messages
	}
	if last && r.req.LastCall != "" {
		result.Messages = slices.Concat(messages, []provider.Message{provider.UserText(r.req.LastCall)})
	}
	return result, nil
}

func (c *caller) marksNewest(noCache bool, messages []provider.Message) bool {
	return anthropicKind(c.kind) && !noCache && len(messages) > 0
}

// afterHistory is the index, in a step's messages, of the first message after the run's own
// history, which is how far into them a step's marks reach. A step is given the system prompt
// the SDK puts before the run's messages, and the history the request handed over sits after
// it; no message of the request's own is a system message.
func afterHistory(messages []provider.Message, history int) int {
	after := history
	for _, m := range messages {
		if m.Role != provider.RoleSystem {
			break
		}
		after++
	}
	return after
}

// stepFinished keeps one model call that finished and gives it to the caller's OnStep. The
// call's own output items are read once the stream is over, so the step the callback is given
// carries no Native. A call whose reply passed the reply limit ends the stream instead, and is
// given to no OnStep: the SDK can finish a step before drain has counted its parts.
func (c *caller) stepFinished(state aisdk.OnStepFinishState) {
	step := Step{
		Blocks: blocksOf(state.Content, c.kind, c.single),
		Usage:  priced(state.Usage, c.price),
		Finish: string(state.FinishReason.Unified),
		Model:  state.Response.ModelID,
	}
	c.mu.Lock()
	c.steps = append(c.steps, step)
	c.text, c.reason = state.Text, state.FinishReason
	c.mu.Unlock()
	if c.replyLimit > 0 && replyBytes(step.Blocks) > c.replyLimit {
		c.pastReplyLimit()
		return
	}
	if c.onStep == nil || c.failure() != nil {
		return
	}
	c.callback("OnStep", func() error { return c.onStep(step) })
}

// replyBytes is the bytes of the reply blocks hold: its prose, its reasoning and its tool calls'
// arguments.
func replyBytes(blocks []Block) int {
	bytes := 0
	for _, block := range blocks {
		switch block.Kind {
		case TextBlock, ThinkingBlock, ReasoningBlock, CompactionBlock:
			bytes += len(block.Text)
		case ToolCallBlock:
			bytes += len(block.Input)
		}
	}
	return bytes
}

// result is the steps that finished, their usage summed and the last reply's text, as they stand.
func (c *caller) result() Result {
	c.mu.Lock()
	defer c.mu.Unlock()
	result := Result{Text: c.text, Steps: slices.Clone(c.steps)}
	for _, step := range c.steps {
		result.Usage = SumUsage(result.Usage, step.Usage)
	}
	return result
}

// lastReason is the finish reason of the last model call that finished.
func (c *caller) lastReason() provider.FinishReason {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reason
}

// ending is why a stream of model calls ended short of a reply, in the words a Result and a
// CallResult carry it: its fault, what happened, and the status and the named wait of the final
// attempt of a call the provider refused.
type ending struct {
	fault      Fault
	detail     string
	status     int
	retryAfter time.Duration
}

// ended is why the stream of model calls ended, read once drain has returned and before any reply
// is: a response or a reply past its limit, the caller's own context ending, the time bound of the
// what, a Run or a Call, passed under callCtx, the provider's content filter or an error status
// refusing the call, a stream that broke, and a stream on which no call finished (replied false).
// An ending with no fault is a stream whose last reply is read next. A callback that failed ended
// the stream whatever else did, so its error is returned, a size fault that tripped in the same
// stream kept on the ending beside it; the caller's context ending is the other error.
func (c *caller) ended(ctx, callCtx context.Context, stream *aisdk.StreamTextResult, replied bool, what string, bound time.Duration) (ending, error) {
	var end ending
	switch {
	case c.transport.overLimit():
		end.fault, end.detail = FaultTooLarge, fmt.Sprintf("a model call's response passed its limit of %d bytes", c.transport.streamLimit)
	case c.replyOverLimit.Load():
		end.fault, end.detail = FaultTooLarge, fmt.Sprintf("a model call's reply passed its limit of %d bytes", c.replyLimit)
	}
	if failure := c.failure(); failure != nil {
		return end, failure
	}
	switch {
	case end.fault == FaultTooLarge:
	case ctx.Err() != nil:
		return end, fmt.Errorf("agentloop: %w", ctx.Err())
	case errors.Is(callCtx.Err(), context.DeadlineExceeded):
		end.fault, end.detail = FaultTime, fmt.Sprintf("the %s went past %s", what, bound)
	case c.transport.contentFiltered() && (stream.Err() != nil || !replied):
		// The provider's own words name the filter's verdict, such as the label it blocked
		// the call for; the SDK's error says no more than the status, so it is the detail
		// only where the body said nothing this package reads.
		end.fault, end.status = FaultContentFilter, c.transport.failedStatus()
		end.detail = fmt.Sprintf("the provider's content filter refused the call with %d", end.status)
		if words := c.transport.contentFilterWords(); words != "" {
			end.detail += " (" + words + ")"
		} else if err := stream.Err(); err != nil {
			end.detail += ": " + c.transport.failure(err).Error()
		}
	case stream.Err() != nil:
		// The status is the transport's record of the call's final attempt, not the SDK's
		// error: the Anthropic provider gives an error event in a stream the endpoint
		// answered 200 a status of its own (a rate_limit_error reads 429).
		end.fault, end.detail = FaultProviderError, c.transport.failure(stream.Err()).Error()
		end.status, end.retryAfter = c.transport.failedStatus(), c.transport.namedWait()
	case !replied:
		end.fault, end.detail = FaultProviderError, "the model made no reply"
	}
	return end, nil
}

// replyFault is the fault the last of steps model calls' reply ended on, read off its raw chunks
// and its finish reason, and "" where it ended on none of these: a call whose chunks never came or
// could not be read, which cannot be given its own output items, a refusal the chunks say, and a
// reply the provider cut for length, stopped for content or ended in an error. what names the
// Run or the Call whose output token bound, outputTokens, a length fault's detail names. It runs
// once drain has returned, so every chunk of every call is in by now.
func (c *caller) replyFault(steps int, what string, outputTokens int) (Fault, string) {
	if c.raw {
		// A step whose chunks never came is a step that cannot be given its own, which is an
		// error rather than a guess, and so is one whose chunks could not be read.
		if len(c.calls) < steps {
			return FaultProviderError, fmt.Sprintf("%d model calls finished but %d sent their chunks", steps, len(c.calls))
		}
		for _, call := range c.calls[:steps] {
			if call.unread != nil {
				return FaultProviderError, fmt.Sprintf("a model call's content blocks could not be read from its chunks: %v", call.unread)
			}
		}
	}
	switch c.kind {
	case OpenAIResponses:
		if refused(c.calls[steps-1].items) {
			return FaultRefusal, "the last reply is a refusal"
		}
	case OpenAIChat:
		// Chat Completions says a refusal in the reply's chunks alone: it stops for
		// "stop" with no content, which is otherwise an empty answer or, where the
		// request asked for a Final object, a malformed one.
		if refusal := c.calls[steps-1].refusal; len(refusal) > 0 {
			return FaultRefusal, fmt.Sprintf("the last reply is a refusal: %.500q", refusal)
		}
	}
	reason := c.lastReason()
	switch reason.Unified {
	case provider.FinishReasonLength:
		// The provider's own reason is in the detail because more than one maps to
		// length: Anthropic ends a reply this way both for max_tokens, the caller's own
		// bound, and for a prompt past the model's context window.
		if outputTokens == 0 {
			return FaultLength, fmt.Sprintf("the provider cut the last reply off for %s using the provider's default output token bound", reason.Raw)
		}
		return FaultLength, fmt.Sprintf("the provider cut the last reply off for %s, with the %s's output token bound at %d",
			reason.Raw, what, outputTokens)
	case provider.FinishReasonContentFilter:
		// The SDK reads Anthropic's refusal stop reason as content-filter too, and that is the
		// model refusing; every other provider word for it is the provider's content filter.
		if reason.Raw == "refusal" {
			return FaultRefusal, fmt.Sprintf("the provider stopped the last reply: %s", reason.Raw)
		}
		return FaultContentFilter, fmt.Sprintf("the provider's content filter stopped the last reply: %s", reason.Raw)
	case provider.FinishReasonError:
		return FaultProviderError, fmt.Sprintf("the last reply ended in an error: %s", reason.Raw)
	}
	return "", ""
}

// finalValue is the object the reply that ended the stream, whose prose is text, is, read against
// the Final schema the caller asked for: FaultMalformed where the reply does not fit it or is no
// object of it.
func finalValue(stream *aisdk.StreamTextResult, text string) (json.RawMessage, Fault, string) {
	if err := stream.OutputError(); err != nil {
		return nil, FaultMalformed, fmt.Sprintf("%v: %.500q", err, text)
	}
	value, ok := stream.OutputValue().(json.RawMessage)
	if !ok {
		return nil, FaultMalformed, fmt.Sprintf("the last reply is no object of the form: %.500q", text)
	}
	return value, "", ""
}

// finish reads the last model call into result: the refusal the call may have ended on, the
// fault it ended on, a last call that still called a tool, and the object the reply was required
// to be when the request asked for one. The output items the calls' chunks carry are native's,
// which Run gives every result.
func (r *run) finish(result *Result, stream *aisdk.StreamTextResult) {
	if result.Fault, result.Detail = r.replyFault(len(result.Steps), "run", r.req.Bounds.OutputTokens); result.Fault != "" {
		return
	}
	if r.lastReason().Unified == provider.FinishReasonToolCalls {
		result.Fault, result.Detail = FaultCalls, fmt.Sprintf("the last of %d model calls still called a tool", r.bound)
		return
	}
	if r.req.Final == nil {
		return
	}
	result.Value, result.Fault, result.Detail = finalValue(stream, result.Text)
}

// native gives each of steps, where its call's own output items were kept (openai-responses, and
// on a Call anthropic-messages and azure-anthropic), those items, which drain kept from
// the call's raw chunks. A step is in steps only once its call finished, so the items of that
// call are whole; c.calls may hold one call more than the steps, the one in progress when the
// stream ended, which no step names, and a step whose chunks never came gets none (replyFault
// faults such a stream).
func (c *caller) native(steps []Step) {
	for i := range steps {
		if i < len(c.calls) {
			steps[i].Native = c.calls[i].native()
		}
	}
}

// refused is whether a call's output items hold a refusal.
func refused(items []json.RawMessage) bool {
	for _, raw := range items {
		var item struct {
			Type    string `json:"type"`
			Content []struct {
				Type string `json:"type"`
			} `json:"content"`
		}
		if json.Unmarshal(raw, &item) != nil || item.Type != "message" {
			continue
		}
		for _, part := range item.Content {
			if part.Type == "refusal" {
				return true
			}
		}
	}
	return false
}

// blocksOf is one model call's content as this package's blocks, in the order the model
// produced it: its thinking or its reasoning, its text with the phase it was produced in, its
// tool calls and their results.
func blocksOf(content []aisdk.ContentPart, kind Kind, single bool) []Block {
	var blocks []Block
	for _, part := range content {
		switch part := part.(type) {
		case aisdk.ReasoningContent:
			blocks = append(blocks, reasoningBlock(part, kind))
		case aisdk.TextContent:
			if single && anthropicKind(kind) && isCompactionJSON(part.ProviderMetadata["anthropic"]) {
				blocks = append(blocks, Block{Kind: CompactionBlock})
			} else if part.Text != "" {
				blocks = append(blocks, Block{Kind: TextBlock, Text: part.Text, Phase: textPhase(part, kind)})
			}
		case aisdk.CustomContent:
			if single && kind == OpenAIResponses && part.Kind == "openai.compaction" {
				if itemID, encrypted, ok := responsesSDK().CompactionMeta(part.ProviderMetadata); ok && encrypted != nil {
					blocks = append(blocks, Block{Kind: CompactionBlock, ItemID: itemID, Encrypted: *encrypted})
				}
			}
		case aisdk.ToolCallContent:
			blocks = append(blocks, Block{Kind: ToolCallBlock, ToolCallID: part.ToolCallID, Name: part.ToolName, Input: part.Input})
		case aisdk.ToolResultContent:
			blocks = append(blocks, Block{
				Kind: ToolResultBlock, ToolCallID: part.ToolCallID, Name: part.ToolName,
				Content: []Block{{Kind: TextBlock, Text: toolText(part.Output)}},
			})
		case aisdk.ToolErrorContent:
			blocks = append(blocks, Block{
				Kind: ToolResultBlock, ToolCallID: part.ToolCallID, Name: part.ToolName,
				Content: []Block{{Kind: TextBlock, Text: fmt.Sprint(part.Error)}}, IsError: true,
			})
		}
	}
	return blocks
}

// toolText is a tool result's output as the model is told it: a tool answers with a JSON string
// of its output, which is what the SDK sends on as the result's text, and anything else is read
// as the JSON it is.
func toolText(output json.RawMessage) string {
	var text string
	if json.Unmarshal(output, &text) == nil {
		return text
	}
	return string(output)
}

// textPhase is the phase an openai-responses text part was produced in, which the provider puts
// in its own metadata and Block.Phase keeps so the part goes back as it came. No other protocol
// gives its text one.
func textPhase(part aisdk.TextContent, kind Kind) string {
	if kind != OpenAIResponses {
		return ""
	}
	phase, _, _ := responsesSDK().Meta(part.ProviderMetadata)
	return phase
}

// reasoningBlock is one reasoning part as the protocol's own block: an OpenAI reasoning item
// with the id and the encrypted content its provider metadata carries, or Anthropic thinking
// with its signature, or redacted thinking's payload. Step.Native stays the authoritative copy.
func reasoningBlock(part aisdk.ReasoningContent, kind Kind) Block {
	if kind == OpenAIResponses {
		_, itemID, encrypted := responsesSDK().Meta(part.ProviderMetadata)
		block := Block{Kind: ReasoningBlock, Text: part.Text, ItemID: itemID}
		if encrypted != nil {
			block.Encrypted = *encrypted
		}
		return block
	}
	var meta struct {
		Signature    string  `json:"signature"`
		RedactedData *string `json:"redactedData"`
	}
	if raw, ok := part.ProviderMetadata["anthropic"]; ok {
		_ = json.Unmarshal(raw, &meta)
	}
	if meta.RedactedData != nil {
		return Block{Kind: ThinkingBlock, Redacted: *meta.RedactedData}
	}
	return Block{Kind: ThinkingBlock, Text: part.Text, Signature: meta.Signature}
}

// priced is one model call's usage and its cost at price, USD per million tokens: input not
// read from the cache, output with its reasoning counted in it, cache writes and cache reads.
// The SDK reads a Chat Completions reply's output as its completion_tokens, which holds the
// reasoning on OpenAI's own usage; where the provider counts the reasoning apart from them
// (reasoningApart), the output adds it. A call the provider reported no count at all for is not
// metered.
func priced(usage provider.Usage, price Price) Usage {
	value := func(n *int) int {
		if n == nil {
			return 0
		}
		return *n
	}
	read, write := value(usage.InputTokens.CacheRead), value(usage.InputTokens.CacheWrite)
	input := value(usage.InputTokens.NoCache)
	if usage.InputTokens.NoCache == nil {
		input = max(value(usage.InputTokens.Total)-read-write, 0)
	}
	reasoning := value(usage.OutputTokens.Reasoning)
	output := value(usage.OutputTokens.Total)
	if reasoning > 0 {
		output += reasoningApart(usage.Raw)
	}
	counted := []*int{
		usage.InputTokens.Total, usage.InputTokens.NoCache, usage.InputTokens.CacheRead, usage.InputTokens.CacheWrite,
		usage.OutputTokens.Total, usage.OutputTokens.Text, usage.OutputTokens.Reasoning,
	}
	counts := Usage{
		Input: input, Output: output, CacheWrite: write, CacheRead: read,
		Reasoning: reasoning, ReasoningReported: reasoningReported(usage),
		Metered: slices.ContainsFunc(counted, func(n *int) bool { return n != nil }),
	}
	counts.CostUSD = price.cost(counts)
	return counts
}

// reasoningApart is the reasoning tokens a Chat Completions usage, raw as the provider sent it,
// counts apart from its completion tokens, and 0 where it counts them among those. A usage whose
// total_tokens is prompt_tokens + completion_tokens + completion_tokens_details.reasoning_tokens,
// with reasoning above 0, counts them apart, as grok-4.7 does; one whose total is
// prompt_tokens + completion_tokens counts them among the completion tokens, OpenAI's convention.
// A usage with no total, or of another protocol's shape, is read as OpenAI's.
func reasoningApart(raw json.RawMessage) int {
	var usage struct {
		Prompt     *int `json:"prompt_tokens"`
		Completion *int `json:"completion_tokens"`
		Total      *int `json:"total_tokens"`
		Details    *struct {
			Reasoning int `json:"reasoning_tokens"`
		} `json:"completion_tokens_details"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &usage) != nil || usage.Prompt == nil || usage.Completion == nil || usage.Total == nil || usage.Details == nil {
		return 0
	}
	if reasoning := usage.Details.Reasoning; reasoning > 0 && *usage.Total == *usage.Prompt+*usage.Completion+reasoning {
		return reasoning
	}
	return 0
}

// reasoningReported says the provider reported a call's reasoning, 0 included. The Chat
// Completions SDK gives a reasoning count of 0 for a usage that holds no
// completion_tokens_details.reasoning_tokens, so a usage of that protocol's shape, raw as the
// provider sent it, reports it only where it holds that field; another protocol's SDK gives a
// count only where its provider sent one.
func reasoningReported(usage provider.Usage) bool {
	if usage.OutputTokens.Reasoning == nil {
		return false
	}
	var chat struct {
		Prompt  *int `json:"prompt_tokens"`
		Details *struct {
			Reasoning *int `json:"reasoning_tokens"`
		} `json:"completion_tokens_details"`
	}
	if len(usage.Raw) == 0 || json.Unmarshal(usage.Raw, &chat) != nil || chat.Prompt == nil {
		return true
	}
	return chat.Details != nil && chat.Details.Reasoning != nil
}

// SumUsage is two usages added, their costs included; the sum is metered where either side is,
// and its reasoning reported where either side's is.
func SumUsage(a, b Usage) Usage {
	return Usage{
		Input: a.Input + b.Input, Output: a.Output + b.Output,
		CacheWrite: a.CacheWrite + b.CacheWrite, CacheRead: a.CacheRead + b.CacheRead,
		Reasoning: a.Reasoning + b.Reasoning, ReasoningReported: a.ReasoningReported || b.ReasoningReported,
		CostUSD: a.CostUSD + b.CostUSD,
		Metered: a.Metered || b.Metered,
	}
}

// openaiEffort is the loop's own effort words in OpenAI's: a model asked for no reasoning at all
// is configured "off" or EffortThinkingOff, which both of OpenAI's protocols name "none". Every
// other word is the provider's own and rides as it is.
func openaiEffort(effort string) string {
	if effort == "off" || effort == EffortThinkingOff {
		return "none"
	}
	return effort
}

// chatOptions is a Chat Completions call at the model's reasoning effort, with a Final reply's
// schema sent as response_format.json_schema in OpenAI's strict mode, so the reply is
// constrained as it is generated rather than only checked afterwards. Strict mode refuses a
// schema outside the subset it compiles — a property left out of required and a union at the
// root among them — and every Final schema is held to that subset before the first call
// (strict.go), so the schemas this package serves are the schemas strict mode takes. The reply
// is still read back against the schema itself, raising FaultMalformed where it does not fit:
// an endpoint that speaks the Chat Completions protocol is not always OpenAI.
func chatOptions(effort string) openaicompatible.OpenAIOptions {
	strict := true
	return openaicompatible.OpenAIOptions{
		ReasoningEffort:  openaiEffort(effort),
		StrictJSONSchema: &strict,
	}
}
