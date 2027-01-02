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

	"github.com/sjawhar/envoy/clock"
)

const placeholderKey = "read-per-call"

func Run(ctx context.Context, req Request) (Result, error) {
	if err := req.validate(); err != nil {
		return Result{}, err
	}
	c, err := newCaller(callSpec{
		model: req.Model, system: req.System, history: req.History, input: req.Input,
		noCache: req.NoCache, final: req.Final, outputTokens: req.Bounds.OutputTokens, time: req.Bounds.Time,
		cacheSystem: req.CacheSystem, session: req.Session,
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
			produced := stream.ResponseMessages()
			messages = slices.Concat(messages, produced[:len(produced)-len(stream.Response().Messages)])
			r.dropped()
			if outOfForm {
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
		messages = slices.Concat(messages, stream.ResponseMessages(), []provider.Message{provider.UserText(refusal)})
		r.askedAgain(refusal)
	}
}

func (r *run) ask(ctx context.Context, opts []aisdk.StreamOption, messages []provider.Message) *aisdk.StreamTextResult {
	stream := aisdk.StreamText(ctx, r.model, slices.Concat([]aisdk.StreamOption{
		aisdk.WithModelMessages(messages...),
		aisdk.WithStopWhen(aisdk.StepCountIs(r.bound - r.before)),
	}, opts)...)
	r.drain(stream)
	return stream
}

func (r *run) callAgain(ctx context.Context, result Result) bool {
	return result.Fault == FaultLength && r.cut < r.req.CallAgainWhenCut &&
		len(result.Steps) < r.bound && ctx.Err() == nil
}

func (r *run) outOfForm(ctx context.Context, result Result) bool {
	return result.Fault == FaultMalformed && anthropicKind(r.kind) && len(r.req.Tools) > 0 &&
		len(result.Steps) < r.bound && ctx.Err() == nil
}

func (r *run) askedAgain(refusal string) {
	r.mu.Lock()
	r.steps[len(r.steps)-1].AskedAgain = refusal
	r.before = len(r.steps)
	r.mu.Unlock()
	r.asked++
}

func (r *run) dropped() {
	r.mu.Lock()
	r.steps[len(r.steps)-1].Dropped = true
	if len(r.steps)-r.before > 1 {
		r.required, r.oneOf = nil, ""
	}
	r.before = len(r.steps)
	r.mu.Unlock()
}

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

func callable(model Model) error {
	if err := model.validate(); err != nil {
		return err
	}
	if kind := model.Endpoint.Kind; !sdkLinked(kind) {
		return fmt.Errorf("agentloop: this binary links no SDK for the %s protocol: a binary that runs it imports github.com/sjawhar/envoy/agentloop/protocols, which registers it", kind)
	}
	return nil
}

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
		model := openaicompatible.New(m.ID,
			openaicompatible.WithBaseURL(endpoint.BaseURL), openaicompatible.WithAPIKey(placeholderKey),
			openaicompatible.WithHTTPClient(client), openaicompatible.WithIncludeUsage(true),
			openaicompatible.WithStructuredOutputs(true))
		return model, chatOptions(m.Effort), nil
	case AzureAnthropic:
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

type callSpec struct {
	model          Model
	system         string
	history, input []Message
	prefix         *RequestPrefix
	noCache        bool
	cacheSystem    bool
	session        string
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

type caller struct {
	kind        Kind
	raw, single bool
	// nativeChat keeps the original JSON stream chunks of a Chat Call; legacy Run only needs
	// those chunks for refusal detection.
	nativeChat bool
	transport  *modelTransport
	model      provider.LanguageModel
	opts       []aisdk.StreamOption
	messages   []provider.Message
	history    int
	at         []int
	clock      Clock
	// marked is how many cache marks the request holds before its messages: the system
	// prompt's (callSpec.cacheSystem). Tools carry none (sdkTool).
	marked      int
	price       Price
	replyLimit  int
	onText      func(delta string) error
	onToolInput func(callID, name string, snapshot json.RawMessage) error
	onPartial   func(call int, snapshot json.RawMessage) error
	onStep      func(Step) error
	calls       []rawCall
	cancel      context.CancelFunc
	final       *finalPartials

	mu     sync.Mutex
	steps  []Step
	text   string
	reason provider.FinishReason
	failed error

	replied        int
	replyOverLimit atomic.Bool
}

func newCaller(spec callSpec) (*caller, error) {
	kind := spec.model.Endpoint.Kind
	var compaction []json.RawMessage
	var history, input []provider.Message
	var historyAt, inputAt []int
	var err error
	newest := -1
	if len(spec.input) > 0 {
		newest = len(spec.history) + len(spec.input) - 1
	}
	if spec.prefix == nil {
		history, historyAt, err = toProvider(spec.history, kind, spec.places, &compaction)
	} else {
		history, historyAt, err = spec.prefix.convert(make([]provider.Message, 0, len(spec.history)+len(spec.input)), spec.history, 0, newest, spec.places, &compaction)
	}
	if err != nil {
		return nil, fmt.Errorf("agentloop: the request's history: %w", err)
	}
	if spec.prefix == nil {
		input, inputAt, err = toProvider(spec.input, kind, spec.places, &compaction)
	} else {
		input, inputAt, err = spec.prefix.convert(history[len(history):], spec.input, len(spec.history), newest, spec.places, &compaction)
	}
	if err != nil {
		return nil, fmt.Errorf("agentloop: the request's input: %w", err)
	}
	messages := append(history, input...)
	if kind == OpenAIChat {
		messages = chatToolImages(messages)
	}
	var at []int
	if spec.places {
		for i, p := range inputAt {
			if p >= 0 {
				inputAt[i] = p + len(history)
			}
		}
		at = append(historyAt, inputAt...)
	}

	clk := cmp.Or[Clock](spec.clock, clock.Real())
	transport := newModelTransport(spec.model.Endpoint, spec.final, spec.log, clk, clk.Now().Add(spec.time))
	transport.session = spec.session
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
	cacheSystem := spec.cacheSystem && !spec.noCache && anthropicKind(kind)
	if !spec.noCache {
		switch {
		case anthropicKind(kind):
			historyMarks := 3
			if cacheSystem {
				historyMarks--
			}
			markAnthropicHistory(messages, len(history), historyMarks)
		case kind == OpenAIResponses:
			markOpenAIHistory(messages, len(history), spec.prefix != nil)
		}
	}

	raw := readsRawChunks(kind) || spec.single && anthropicKind(kind)
	c := &caller{
		kind: kind, raw: raw, single: spec.single,
		nativeChat: spec.single && kind == OpenAIChat,
		transport:  transport, model: model, messages: messages, history: len(history), clock: clk,
		at:    at,
		price: spec.model.Price, replyLimit: spec.replyLimit,
		onText: spec.onText, onPartial: spec.onPartial, onStep: spec.onStep,
	}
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
	if spec.system != "" && cacheSystem {
		c.opts = append(c.opts, aisdk.WithSystemMessages(aisdk.SystemModelMessage{
			Content: spec.system, ProviderOptions: withOption(nil, anthropicSDK().CacheMark()),
		}))
		c.marked = 1
	} else if spec.system != "" {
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

type run struct {
	*caller
	req Request

	before, asked, cut, bound int
	required                  []string
	oneOf                     string
	unforced                  bool

	order callOrder

	numbering sync.Mutex
	indexes   map[string]int
	next      int
}

func readsRawChunks(kind Kind) bool {
	return kind == OpenAIResponses || kind == OpenAIChat
}

// rawCall is what one model call's raw provider chunks held of what its protocol reads back:
// the output items an openai-responses stream reported done, each byte for byte as the event
// carried it; the content blocks an anthropic-messages or azure-anthropic stream carried, built
// from its events, which the call keeps anyway (wire), once the stream has ended (read), and the
// first error building them met, unread; and the refusal an openai-chat stream carried, pieced
// together as the model wrote it.
type rawCall struct {
	items   []json.RawMessage
	wire    []json.RawMessage
	content AnthropicContent
	// fed is how many of wire content has read.
	fed     int
	unread  error
	refusal []byte
}

// read gives content the call's events it has not read yet, and keeps the first error that met.
// A stream's events are read only once it has ended, as only then does anything ask for its blocks:
// while it streams, the call holds its events once, in wire, and no content blocks beside them.
func (c *rawCall) read() error {
	for ; c.content != nil && c.fed < len(c.wire); c.fed++ {
		if err := c.content.Add(c.wire[c.fed]); err != nil && c.unread == nil {
			c.unread = err
		}
	}
	return c.unread
}

// native is the call's own output: Responses output items, Anthropic content blocks, or the
// original JSON stream chunks of a Chat Call.
func (c *rawCall) native() []json.RawMessage {
	if c.content != nil {
		_ = c.read()
		return c.content.Blocks()
	}
	return c.items
}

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
	var drafts map[string]*toolInputDraft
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
		case aisdk.StreamToolInputStart:
			if c.onToolInput != nil && !part.ProviderExecuted && part.ID != "" && part.ToolName != "" && part.InputEncoding != provider.ToolInputEncodingText {
				if drafts == nil {
					drafts = make(map[string]*toolInputDraft)
				}
				drafts[part.ID] = &toolInputDraft{name: part.ToolName, json: finalPartials{Output: toolInputJSON}}
			}
		case aisdk.StreamToolInputEnd:
			delete(drafts, part.ID)
		case aisdk.StreamToolInputDelta:
			c.reply(len(part.Delta))
			draft := drafts[part.ID]
			if draft == nil || part.Delta == "" || c.replyOverLimit.Load() || c.failure() != nil {
				continue
			}
			if raw, ok := draft.append(part.Delta); ok {
				c.callback("OnToolInput", func() error { return c.onToolInput(part.ID, draft.name, raw) })
			}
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

func (c *caller) reply(bytes int) {
	c.replied += bytes
	if c.replyLimit > 0 && c.replied > c.replyLimit {
		c.pastReplyLimit()
	}
}

func (c *caller) pastReplyLimit() {
	if !c.replyOverLimit.Swap(true) {
		c.cancel()
	}
}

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

func (c *caller) readRaw(raw json.RawMessage) {
	if len(c.calls) == 0 || len(raw) == 0 {
		return
	}
	call := &c.calls[len(c.calls)-1]
	switch {
	case call.content != nil:
		// Read into content blocks once the stream has ended (rawCall.read).
		call.wire = append(call.wire, raw)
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
		if c.nativeChat {
			call.items = append(call.items, raw)
		}
		for _, choice := range chunk.Choices {
			call.refusal = append(append(call.refusal, choice.Delta.Refusal...), choice.Message.Refusal...)
		}
	}
}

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

func (c *caller) result() Result {
	c.mu.Lock()
	defer c.mu.Unlock()
	result := Result{Text: c.text, Steps: slices.Clone(c.steps)}
	for _, step := range c.steps {
		result.Usage = SumUsage(result.Usage, step.Usage)
	}
	return result
}

func (c *caller) lastReason() provider.FinishReason {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reason
}

type ending struct {
	fault      Fault
	detail     string
	status     int
	retryAfter time.Duration
}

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
	case c.transport.idled.Load() && c.transport.failedStatus() == 0:
		end.fault, end.detail = FaultTime, fmt.Sprintf("the model stream sent no bytes for %s", streamIdleLimit)
	case c.transport.contentFiltered() && (stream.Err() != nil || !replied):
		end.fault, end.status = FaultContentFilter, c.transport.failedStatus()
		end.detail = fmt.Sprintf("the provider's content filter refused the call with %d", end.status)
		if words := c.transport.contentFilterWords(); words != "" {
			end.detail += " (" + words + ")"
		} else if err := stream.Err(); err != nil {
			end.detail += ": " + c.transport.failure(err).Error()
		}
	case stream.Err() != nil:
		end.fault, end.detail = FaultProviderError, c.transport.failure(stream.Err()).Error()
		end.status, end.retryAfter = c.transport.failedStatus(), c.transport.namedWait()
	case !replied:
		end.fault, end.detail = FaultProviderError, "the model made no reply"
	}
	return end, nil
}

func (c *caller) replyFault(steps int, what string, outputTokens int) (Fault, string) {
	reason := c.lastReason()
	if reason.Unified == provider.FinishReasonLength {
		// A positive length stop can cut the last tool arguments mid-JSON. Keep the
		// partial reply and the provider's stop even if a native block could not be built.
		if outputTokens == 0 {
			return FaultLength, fmt.Sprintf("the provider cut the last reply off for %s using the provider's default output token bound", reason.Raw)
		}
		return FaultLength, fmt.Sprintf("the provider cut the last reply off for %s, with the %s's output token bound at %d",
			reason.Raw, what, outputTokens)
	}
	if c.raw {
		if len(c.calls) < steps {
			return FaultProviderError, fmt.Sprintf("%d model calls finished but %d sent their chunks", steps, len(c.calls))
		}
		for i := range c.calls[:steps] {
			if err := c.calls[i].read(); err != nil {
				return FaultProviderError, fmt.Sprintf("a model call's content blocks could not be read from its chunks: %v", err)
			}
		}
	}
	switch c.kind {
	case OpenAIResponses:
		if refused(c.calls[steps-1].items) {
			return FaultRefusal, "the last reply is a refusal"
		}
	case OpenAIChat:
		if refusal := c.calls[steps-1].refusal; len(refusal) > 0 {
			return FaultRefusal, fmt.Sprintf("the last reply is a refusal: %.500q", refusal)
		}
	}
	switch reason.Unified {
	case provider.FinishReasonContentFilter:
		if reason.Raw == "refusal" {
			return FaultRefusal, fmt.Sprintf("the provider stopped the last reply: %s", reason.Raw)
		}
		return FaultContentFilter, fmt.Sprintf("the provider's content filter stopped the last reply: %s", reason.Raw)
	case provider.FinishReasonError:
		return FaultProviderError, fmt.Sprintf("the last reply ended in an error: %s", reason.Raw)
	}
	return "", ""
}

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

func (c *caller) native(steps []Step) {
	for i := range steps {
		if i < len(c.calls) {
			steps[i].Native = c.calls[i].native()
			steps[i].Wire = c.calls[i].wire
		}
	}
}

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

func toolText(output json.RawMessage) string {
	var text string
	if json.Unmarshal(output, &text) == nil {
		return text
	}
	return string(output)
}

func textPhase(part aisdk.TextContent, kind Kind) string {
	if kind != OpenAIResponses {
		return ""
	}
	phase, _, _ := responsesSDK().Meta(part.ProviderMetadata)
	return phase
}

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

func SumUsage(a, b Usage) Usage {
	return Usage{
		Input: a.Input + b.Input, Output: a.Output + b.Output,
		CacheWrite: a.CacheWrite + b.CacheWrite, CacheRead: a.CacheRead + b.CacheRead,
		Reasoning: a.Reasoning + b.Reasoning, ReasoningReported: a.ReasoningReported || b.ReasoningReported,
		CostUSD:   a.CostUSD + b.CostUSD,
		Metered:   a.Metered || b.Metered,
		Estimated: a.Estimated || b.Estimated,
	}
}

func openaiEffort(effort string) string {
	if effort == "off" || effort == EffortThinkingOff {
		return "none"
	}
	return effort
}

func chatOptions(effort string) openaicompatible.OpenAIOptions {
	strict := true
	return openaicompatible.OpenAIOptions{
		ReasoningEffort:  openaiEffort(effort),
		StrictJSONSchema: &strict,
	}
}
