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
	kind := req.Model.Endpoint.Kind
	history, err := toProvider(req.History, kind)
	if err != nil {
		return Result{}, fmt.Errorf("agentloop: the request's history: %w", err)
	}
	input, err := toProvider(req.Input, kind)
	if err != nil {
		return Result{}, fmt.Errorf("agentloop: the request's input: %w", err)
	}
	messages := append(history, input...)

	c := cmp.Or[Clock](req.Clock, clock.Real())
	end := c.Now().Add(req.Bounds.Time)
	transport := newModelTransport(req.Model.Endpoint, req.Final, req.Log, c, end)
	transport.session = req.Session
	if req.base != nil {
		transport.base = req.base
	}
	transport.deployment, transport.streamLimit = deploymentOf(req.Model), req.StreamLimit
	model, options, err := languageModel(req, transport.client())
	if err != nil {
		return Result{}, err
	}
	historyMarks := 3
	if req.CacheSystem {
		historyMarks = 2
	}
	if !req.NoCache {
		switch {
		case anthropicKind(kind):
			markAnthropicHistory(messages, len(history), historyMarks)
		case kind == OpenAIResponses:
			markOpenAIHistory(messages, len(history))
		}
	}

	r := &run{
		req: req, kind: kind, history: len(history), bound: req.Bounds.Calls,
		indexes: make(map[string]int, len(req.Tools)), next: req.FirstToolIndex + 1,
		unforced: refusesForcedToolUse(kind, req.Model.ID),
	}
	if req.OnWait != nil {
		transport.onWait = func(until time.Time) {
			r.callback("OnWait", func() error {
				req.OnWait(until)
				return nil
			})
		}
	}
	opts := []aisdk.StreamOption{
		aisdk.WithMaxOutputTokens(req.Bounds.OutputTokens),
		aisdk.WithProviderOptions(options),
		aisdk.WithMaxRetries(0),
		aisdk.WithPrepareStep(r.prepareStep),
		aisdk.OnStepFinish(r.stepFinished),
	}
	if readsRawChunks(kind) {
		opts = append(opts, aisdk.WithIncludeRawChunks())
	}
	if req.System != "" {
		system := aisdk.SystemModelMessage{Content: req.System}
		if req.CacheSystem && !req.NoCache && anthropicKind(kind) {
			system.ProviderOptions = withOption(nil, anthropicSDK().CacheMark())
		}
		opts = append(opts, aisdk.WithSystemMessages(system))
	}
	if req.Final != nil {
		final, err := finalOutput(req.Final)
		if err != nil {
			return Result{}, err
		}
		final.limit, final.over = req.ReplyLimit, r.pastReplyLimit
		opts = append(opts, aisdk.WithOutput(final))
		r.final = final
	}
	set, err := r.toolSet()
	if err != nil {
		return Result{}, err
	}
	if len(set) > 0 {
		opts = append(opts, aisdk.WithTools(set))
	}

	runCtx, cancel := c.WithTimeout(ctx, req.Bounds.Time)
	defer cancel()
	r.cancel = cancel
	for {
		stream := r.ask(runCtx, model, opts, messages)
		result := r.result()
		r.native(&result)
		failure := r.failure()
		switch {
		case transport.overLimit():
			result.Fault, result.Detail = FaultTooLarge, fmt.Sprintf("a model call's response passed its limit of %d bytes", req.StreamLimit)
		case r.replyOverLimit.Load():
			result.Fault, result.Detail = FaultTooLarge, fmt.Sprintf("a model call's reply passed its limit of %d bytes", req.ReplyLimit)
		}
		switch {
		case failure != nil:
			return result, failure
		case result.Fault == FaultTooLarge:
		case ctx.Err() != nil:
			return result, fmt.Errorf("agentloop: %w", ctx.Err())
		case errors.Is(runCtx.Err(), context.DeadlineExceeded):
			result.Fault, result.Detail = FaultTime, fmt.Sprintf("the run went past %s", req.Bounds.Time)
		case transport.contentFiltered() && (stream.Err() != nil || len(result.Steps) == r.before):
			result.Fault, result.Status = FaultContentFilter, transport.failedStatus()
			result.Detail = fmt.Sprintf("the provider's content filter refused the call with %d", result.Status)
			if words := transport.contentFilterWords(); words != "" {
				result.Detail += " (" + words + ")"
			} else if err := stream.Err(); err != nil {
				result.Detail += ": " + transport.failure(err).Error()
			}
		case stream.Err() != nil:
			result.Fault, result.Detail = FaultProviderError, transport.failure(stream.Err()).Error()
			result.Status, result.RetryAfter = transport.failedStatus(), transport.namedWait()
		case len(result.Steps) == r.before:
			result.Fault, result.Detail = FaultProviderError, "the model made no reply"
		default:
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

func (r *run) ask(ctx context.Context, model provider.LanguageModel, opts []aisdk.StreamOption, messages []provider.Message) *aisdk.StreamTextResult {
	stream := aisdk.StreamText(ctx, model, slices.Concat([]aisdk.StreamOption{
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
	if err := req.Model.validate(); err != nil {
		return err
	}
	if kind := req.Model.Endpoint.Kind; !sdkLinked(kind) {
		return fmt.Errorf("agentloop: this binary links no SDK for the %s protocol: a binary that runs it imports github.com/sjawhar/envoy/agentloop/protocols, which registers it", kind)
	}
	if req.Check != nil && req.Final == nil {
		return errors.New("agentloop: the request checks a final object it does not ask for")
	}
	named := make(map[string]bool, len(req.Tools))
	for _, t := range req.Tools {
		switch {
		case t.Name == "":
			return errors.New("agentloop: a tool has no name")
		case t.Run == nil:
			return fmt.Errorf("agentloop: tool %s runs nothing", t.Name)
		case named[t.Name]:
			return fmt.Errorf("agentloop: tool %s is registered twice", t.Name)
		}
		named[t.Name] = true
	}
	return nil
}

func languageModel(req Request, client *http.Client) (provider.LanguageModel, provider.ProviderOption, error) {
	endpoint := req.Model.Endpoint
	switch endpoint.Kind {
	case AnthropicMessages:
		sdk := anthropicSDK()
		return sdk.Model(endpoint.BaseURL, req.Model.ID, client), sdk.Options(req.Model.Effort), nil
	case OpenAIResponses:
		sdk := responsesSDK()
		return sdk.Model(endpoint.BaseURL, req.Model.ID, client), sdk.Options(openaiEffort(req.Model.Effort)), nil
	case OpenAIChat:
		model := openaicompatible.New(req.Model.ID,
			openaicompatible.WithBaseURL(endpoint.BaseURL), openaicompatible.WithAPIKey(placeholderKey),
			openaicompatible.WithHTTPClient(client), openaicompatible.WithIncludeUsage(true),
			openaicompatible.WithStructuredOutputs(true))
		return model, chatOptions(req.Model.Effort), nil
	case AzureAnthropic:
		deployment := endpoint.Deployment
		if deployment == "" {
			deployment = req.Model.ID
		}
		sdk := anthropicSDK()
		model, err := sdk.AzureModel(endpoint.BaseURL, req.Model.ID, deployment, endpoint.Token, client)
		if err != nil {
			return nil, nil, fmt.Errorf("agentloop: the %s endpoint: %w", endpoint.Kind, err)
		}
		return model, sdk.Options(req.Model.Effort), nil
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

type run struct {
	req    Request
	kind   Kind
	calls  []rawCall
	cancel context.CancelFunc

	history                   int
	before, asked, cut, bound int
	required                  []string
	oneOf                     string
	unforced                  bool
	final                     *finalPartials

	mu     sync.Mutex
	steps  []Step
	text   string
	reason provider.FinishReason
	failed error

	order callOrder

	numbering sync.Mutex
	indexes   map[string]int
	next      int

	replied        int
	replyOverLimit atomic.Bool
}

func readsRawChunks(kind Kind) bool {
	return kind == OpenAIResponses || kind == OpenAIChat
}

type rawCall struct {
	items   []json.RawMessage
	refusal []byte
}

func (r *run) drain(stream *aisdk.StreamTextResult) {
	var partials sync.WaitGroup
	partials.Add(1)
	go func() {
		defer partials.Done()
		for tagged := range stream.PartialOutputStream() {
			if r.req.OnPartial == nil || r.failure() != nil {
				continue
			}
			call, snapshot := untag(tagged)
			r.callback("OnPartial", func() error { return r.req.OnPartial(call, snapshot) })
		}
	}()
	for part := range stream.FullStream() {
		switch part := part.(type) {
		case aisdk.StreamStartStep:
			r.calls = append(r.calls, rawCall{})
			r.replied = 0
		case aisdk.StreamRaw:
			r.readRaw(part.RawValue)
		case aisdk.StreamReasoningDelta:
			r.reply(len(part.Text))
		case aisdk.StreamToolInputDelta:
			r.reply(len(part.Delta))
		case aisdk.StreamTextDelta:
			r.reply(len(part.Text))
			if r.req.OnText == nil || r.failure() != nil {
				continue
			}
			r.callback("OnText", func() error { return r.req.OnText(part.Text) })
		}
	}
	partials.Wait()
}

func (r *run) reply(bytes int) {
	r.replied += bytes
	if r.req.ReplyLimit > 0 && r.replied > r.req.ReplyLimit {
		r.pastReplyLimit()
	}
}

func (r *run) pastReplyLimit() {
	if !r.replyOverLimit.Swap(true) {
		r.cancel()
	}
}

func (r *run) callback(name string, call func() error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.Error("agentloop: a callback panicked", "callback", name, "panic", recovered, "stack", string(debug.Stack()))
			r.fail(fmt.Errorf("agentloop: the %s callback panicked: %v", name, recovered))
		}
	}()
	if err := call(); err != nil {
		r.fail(err)
	}
}

func (r *run) readRaw(raw json.RawMessage) {
	if len(r.calls) == 0 || len(raw) == 0 {
		return
	}
	call := &r.calls[len(r.calls)-1]
	switch r.kind {
	case OpenAIResponses:
		var event struct {
			Type string          `json:"type"`
			Item json.RawMessage `json:"item"`
		}
		if json.Unmarshal(raw, &event) == nil && event.Type == "response.output_item.done" {
			call.items = append(call.items, event.Item)
		}
	case OpenAIChat:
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

func (r *run) fail(err error) {
	r.mu.Lock()
	if r.failed == nil {
		r.failed = err
	}
	r.mu.Unlock()
	r.cancel()
}

func (r *run) failure() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.failed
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
	if anthropicKind(r.kind) && !r.req.NoCache && len(messages) > 0 {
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

func (r *run) stepFinished(state aisdk.OnStepFinishState) {
	step := Step{
		Blocks: blocksOf(state.Content, r.kind),
		Usage:  priced(state.Usage, r.req.Model.Price),
		Finish: string(state.FinishReason.Unified),
		Model:  state.Response.ModelID,
	}
	r.mu.Lock()
	r.steps = append(r.steps, step)
	r.text, r.reason = state.Text, state.FinishReason
	r.mu.Unlock()
	if r.req.ReplyLimit > 0 && replyBytes(step.Blocks) > r.req.ReplyLimit {
		r.pastReplyLimit()
		return
	}
	if r.req.OnStep == nil || r.failure() != nil {
		return
	}
	r.callback("OnStep", func() error { return r.req.OnStep(step) })
}

func replyBytes(blocks []Block) int {
	bytes := 0
	for _, block := range blocks {
		switch block.Kind {
		case TextBlock, ThinkingBlock, ReasoningBlock:
			bytes += len(block.Text)
		case ToolCallBlock:
			bytes += len(block.Input)
		}
	}
	return bytes
}

func (r *run) result() Result {
	r.mu.Lock()
	defer r.mu.Unlock()
	result := Result{Text: r.text, Steps: slices.Clone(r.steps)}
	for _, step := range r.steps {
		result.Usage = SumUsage(result.Usage, step.Usage)
	}
	return result
}

func (r *run) finish(result *Result, stream *aisdk.StreamTextResult) {
	r.mu.Lock()
	reason := r.reason
	r.mu.Unlock()
	if readsRawChunks(r.kind) && len(r.calls) < len(result.Steps) {
		result.Fault, result.Detail = FaultProviderError,
			fmt.Sprintf("%d model calls finished but %d sent their chunks", len(result.Steps), len(r.calls))
		return
	}
	switch r.kind {
	case OpenAIResponses:
		if refused(r.calls[len(result.Steps)-1].items) {
			result.Fault, result.Detail = FaultRefusal, "the last reply is a refusal"
			return
		}
	case OpenAIChat:
		if refusal := r.calls[len(result.Steps)-1].refusal; len(refusal) > 0 {
			result.Fault, result.Detail = FaultRefusal, fmt.Sprintf("the last reply is a refusal: %.500q", refusal)
			return
		}
	}
	switch reason.Unified {
	case provider.FinishReasonLength:
		result.Fault, result.Detail = FaultLength, fmt.Sprintf("the provider cut the last reply off for %s, with the run's output token bound at %d",
			reason.Raw, r.req.Bounds.OutputTokens)
		return
	case provider.FinishReasonContentFilter:
		if reason.Raw == "refusal" {
			result.Fault, result.Detail = FaultRefusal, fmt.Sprintf("the provider stopped the last reply: %s", reason.Raw)
			return
		}
		result.Fault, result.Detail = FaultContentFilter, fmt.Sprintf("the provider's content filter stopped the last reply: %s", reason.Raw)
		return
	case provider.FinishReasonError:
		result.Fault, result.Detail = FaultProviderError, fmt.Sprintf("the last reply ended in an error: %s", reason.Raw)
		return
	case provider.FinishReasonToolCalls:
		result.Fault, result.Detail = FaultCalls, fmt.Sprintf("the last of %d model calls still called a tool", r.bound)
		return
	}
	if r.req.Final == nil {
		return
	}
	if err := stream.OutputError(); err != nil {
		result.Fault, result.Detail = FaultMalformed, fmt.Sprintf("%v: %.500q", err, result.Text)
		return
	}
	value, ok := stream.OutputValue().(json.RawMessage)
	if !ok {
		result.Fault, result.Detail = FaultMalformed, fmt.Sprintf("the last reply is no object of the form: %.500q", result.Text)
		return
	}
	result.Value = value
}

func (r *run) native(result *Result) {
	if r.kind != OpenAIResponses {
		return
	}
	for i := range result.Steps {
		if i < len(r.calls) {
			result.Steps[i].Native = r.calls[i].items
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

func blocksOf(content []aisdk.ContentPart, kind Kind) []Block {
	var blocks []Block
	for _, part := range content {
		switch part := part.(type) {
		case aisdk.ReasoningContent:
			blocks = append(blocks, reasoningBlock(part, kind))
		case aisdk.TextContent:
			if part.Text != "" {
				blocks = append(blocks, Block{Kind: TextBlock, Text: part.Text, Phase: textPhase(part, kind)})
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
