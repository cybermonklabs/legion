package agentloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	aisdk "github.com/grafana/ai-sdk"
	"github.com/grafana/ai-sdk/provider"
)

// ToolSpec is a tool a Call offers the model: the name the model calls it by, what the model is
// told it is for, and the JSON schema of its arguments. A Call runs no tool, so nothing here runs.
type ToolSpec struct {
	Name, Description string
	Schema            json.RawMessage
}

// ToolChoiceType is what a Call's reply may or must do with the tools the call offers.
type ToolChoiceType string

// The tool choices a Call may send.
const (
	// ToolChoiceAuto, the zero value, lets the model call any tool the call offers, or none.
	ToolChoiceAuto ToolChoiceType = ""
	// ToolChoiceNone offers the tools and lets the model call none of them.
	ToolChoiceNone ToolChoiceType = "none"
	// ToolChoiceRequired makes the model call at least one of the tools the call offers.
	ToolChoiceRequired ToolChoiceType = "required"
	// ToolChoiceTool makes the model call the one tool ToolChoice.Name names.
	ToolChoiceTool ToolChoiceType = "tool"
)

// ToolChoice is the tool choice a Call sends: its Type, and for ToolChoiceTool the Name of the
// tool, one of CallRequest.Tools.
type ToolChoice struct {
	Type ToolChoiceType
	Name string
}

// CallRequest is one model call: what to call, what to send it, the tools it is offered and the
// limits of the call.
type CallRequest struct {
	Model       Model
	System      string
	History     []Message
	Input       []Message
	Prefix      *RequestPrefix
	Tools       []ToolSpec
	ToolChoice  ToolChoice
	ToolChanges []ToolChange
	Final       json.RawMessage
	NoCache     bool
	// Compact asks for provider compaction instead of a normal reply.
	Compact *CompactRequest
	// OutputTokens may be unset for a Responses compaction. A limit on that request
	// must be at least OpenAICompactionMinOutputTokens.
	OutputTokens int
	Time         time.Duration
	StreamLimit  int64
	ReplyLimit   int
	OnText       func(delta string) error
	// OnToolInput gets successive JSON object snapshots of streamed tool arguments.
	// Snapshots are provisional, not validated arguments or evidence that a tool ran.
	OnToolInput func(callID, name string, snapshot json.RawMessage) error
	OnWait      func(until time.Time)
	Log         *slog.Logger
	Clock       Clock
	// BeforeSend can delay or refuse the first send of the encoded request.
	BeforeSend func(ctx context.Context, host string, bytes int64) error

	base http.RoundTripper
	// extraMarks marks more of the request's messages after this package's own cache marks, as
	// only this package's tests do: a request that holds more marks than the adapter keeps.
	extraMarks func(messages []provider.Message)
}

// CallResult is the outcome of one Call. A reply the provider sent whole is in Step, and so it is
// on no fault and on FaultLength, FaultRefusal, FaultMalformed and a FaultContentFilter the
// provider stopped the reply for; on every other fault, a stream that broke, a call that never
// answered, a response or a reply past its limit, a call past its time, Step is zero and
// FinishRaw empty, so a caller saves nothing of a reply it does not hold whole.
type CallResult struct {
	Step            Step
	Value           json.RawMessage
	FinishRaw       string
	Fault           Fault
	Detail          string
	Status          int
	RetryAfter      time.Duration
	unansweredUsage Usage
}

// AttemptUsage reports priced usage even when no complete reply is safe to return.
func (r CallResult) AttemptUsage() Usage {
	if r.unansweredUsage != (Usage{}) {
		return r.unansweredUsage
	}
	return r.Step.Usage
}

// Call makes one model call and runs no tool: the model is offered Tools, and every tool call it
// makes comes back in the Step unrun (doc.go, "One call"). Every outcome of the call is a
// CallResult: the reply, or a Fault saying why the call ended short of one. The error is for a
// request Call cannot make at all, for the caller's context ending, and for an OnText or
// OnToolInput callback that returned an error or panicked. On error, only AttemptUsage may be set.
func Call(ctx context.Context, req CallRequest) (CallResult, error) {
	if err := req.validate(); err != nil {
		return CallResult{}, err
	}
	compacting := req.Compact != nil
	forced := false
	if compacting {
		// The SDK checks the reply for a forced tool call or a Final object.
		// A compaction reply returns neither.
		forced = req.ToolChoice.Type == ToolChoiceRequired || req.ToolChoice.Type == ToolChoiceTool
		if forced {
			req.ToolChoice = ToolChoice{}
		}
		req.Final = nil
	}
	plan, err := req.toolPlan()
	if err != nil {
		return CallResult{}, err
	}
	if compacting && (plan.choice.Type == ToolChoiceTool || plan.choice.Type == ToolChoiceRequired) {
		forced = true
		plan.choice = ToolChoice{}
	}
	// The transport rewrites the envelope without changing the cached prompt groups.
	// A tool change's system message stays with the SDK (independentItems) to set its betas.
	prefix := req.Prefix
	var field string
	var shape promptShape
	if prefix != nil {
		field, shape = promptFormat(req.Model.Endpoint.Kind)
	}
	if field == "" {
		prefix = nil
	} else {
		prefix.resetFor(req)
	}
	c, err := newCaller(callSpec{
		model: req.Model, system: req.System, history: req.History, input: req.Input,
		noCache: req.NoCache, final: req.Final, outputTokens: req.OutputTokens, time: req.Time,
		streamLimit: req.StreamLimit, replyLimit: req.ReplyLimit,
		onText: req.OnText, onWait: req.OnWait, log: req.Log, clock: req.Clock, base: req.base, single: true,
		places: len(plan.systems) > 0, prefix: prefix, compact: req.Compact,
	})
	if err != nil {
		return CallResult{}, err
	}
	c.onToolInput = req.OnToolInput
	c.transport.beforeSend = req.BeforeSend
	c.transport.compactionDropsChoice = forced
	if c.marksNewest(req.NoCache, c.messages) {
		markCache(c.messages, len(c.messages)-1)
	}
	if req.extraMarks != nil {
		req.extraMarks(c.messages)
	}
	if c.messages, c.transport.tools, err = plan.place(c.messages, c.at); err != nil {
		return CallResult{}, err
	}
	tools, err := toolSpecs(req.Tools)
	if err != nil {
		return CallResult{}, err
	}
	m := &callStreamModel{LanguageModel: c.model, transport: c.transport}
	if prefix != nil {
		m.prompt, m.skip = prefix.prepare(field, shape, c.messages, c.marked)
		m.pieces = prefix.pieces
	}
	c.model = m
	opts := c.callOptions(tools, providerChoice(req.Model, plan.choice))
	c.transport.meter = new(attemptMeter)

	callCtx, cancel := c.clock.WithTimeout(ctx, req.Time)
	defer cancel()
	c.cancel = cancel
	stream := aisdk.StreamText(callCtx, c.model, opts...)
	c.drain(stream)
	result := c.result()
	end, err := c.ended(ctx, callCtx, stream, len(result.Steps) > 0, "call", req.Time)
	if err != nil {
		return CallResult{unansweredUsage: c.transport.attemptUsage(c.price, c.replied, Usage{})}, err
	}
	if end.fault != "" {
		return CallResult{Fault: end.fault, Detail: end.detail, Status: end.status, RetryAfter: end.retryAfter,
			unansweredUsage: c.transport.attemptUsage(c.price, c.replied, Usage{})}, nil
	}
	out := c.callResult(result, stream, req)
	if out.Fault == FaultProviderError || out.Fault == FaultTooLarge {
		out.unansweredUsage = c.transport.attemptUsage(c.price, c.replied, Usage{})
	} else {
		out.Step.Usage = c.transport.attemptUsage(c.price, c.replied, out.Step.Usage)
	}
	return out, nil
}

func (c *caller) callOptions(tools aisdk.ToolSet, choice *provider.ToolChoice) []aisdk.StreamOption {
	extra := [4]aisdk.StreamOption{
		aisdk.WithModelMessages(c.messages...),
		aisdk.WithStopWhen(aisdk.StepCountIs(1)),
	}
	opts := extra[:2]
	if len(tools) > 0 {
		opts = append(opts, aisdk.WithTools(tools))
	}
	if choice != nil {
		opts = append(opts, aisdk.WithToolChoice(*choice))
	}
	return slices.Concat(c.opts, opts)
}

func (c *caller) callResult(result Result, stream *aisdk.StreamTextResult, req CallRequest) CallResult {
	c.native(result.Steps)
	reason := c.lastReason()
	out := CallResult{Step: result.Steps[0], FinishRaw: reason.Raw}
	out.Fault, out.Detail = c.replyFault(1, "call", req.OutputTokens)
	if out.Fault != FaultProviderError && anthropicKind(c.kind) && !attachAnthropicCompaction(&out.Step) {
		return CallResult{Fault: FaultProviderError, Detail: "the provider's compaction blocks did not match its stream"}
	}
	switch {
	case out.Fault == FaultProviderError:
		return CallResult{Fault: out.Fault, Detail: out.Detail}
	case out.Fault != "":
	case reason.Unified == provider.FinishReasonOther && reason.Raw == "":
		return CallResult{Fault: FaultProviderError, Detail: "the stream ended before the provider said why the reply ended"}
	case anthropicKind(c.kind) && reason.Raw == "compaction":
		// A whole summary can arrive on the start event, with no text delta to count.
		if c.replyLimit > 0 && replyBytes(out.Step.Blocks) > c.replyLimit {
			return CallResult{Fault: FaultTooLarge, Detail: fmt.Sprintf("a model call's reply passed its limit of %d bytes", c.replyLimit)}
		}
	case reason.Unified != provider.FinishReasonToolCalls && req.Final != nil:
		out.Value, out.Fault, out.Detail = finalValue(stream, result.Text)
	}
	return out
}

func (req CallRequest) validate() error {
	kind := req.Model.Endpoint.Kind
	responsesCompact := req.Compact != nil && kind == OpenAIResponses
	switch {
	case req.Time <= 0, req.OutputTokens < 0, req.OutputTokens == 0 && !responsesCompact:
		return errors.New("agentloop: the call has no output token or time bound")
	case responsesCompact && req.OutputTokens > 0 && req.OutputTokens < OpenAICompactionMinOutputTokens:
		return fmt.Errorf("agentloop: the Responses API requires max_output_tokens of at least %d with compaction_trigger, got %d",
			OpenAICompactionMinOutputTokens, req.OutputTokens)
	}
	if err := callable(req.Model); err != nil {
		return err
	}
	if req.Compact != nil && !anthropicKind(kind) && !responsesCompact {
		return fmt.Errorf("agentloop: the %s protocol does not support provider compaction", kind)
	}
	named := make(map[string]bool, len(req.Tools))
	for _, t := range req.Tools {
		if err := rememberToolName(named, t.Name, "offered"); err != nil {
			return err
		}
	}
	switch choice := req.ToolChoice; choice.Type {
	case ToolChoiceAuto, ToolChoiceNone:
	case ToolChoiceRequired:
		if len(req.Tools) == 0 {
			return errors.New("agentloop: the call requires a tool call and offers no tool")
		}
	case ToolChoiceTool:
		if !named[choice.Name] {
			return fmt.Errorf("agentloop: the call's tool choice names tool %q, which it does not offer", choice.Name)
		}
	default:
		return fmt.Errorf("agentloop: the call's tool choice is %q, which is none of auto, none, required and tool", choice.Type)
	}
	messages := len(req.History) + len(req.Input)
	for i, change := range req.ToolChanges {
		switch {
		case change.After < 0 || change.After >= messages:
			return fmt.Errorf("agentloop: tool change %d follows message %d, and the call holds %d messages", i, change.After, messages)
		case i > 0 && change.After <= req.ToolChanges[i-1].After:
			return fmt.Errorf("agentloop: tool change %d follows message %d, which is not after the change before it: changes go in order, one per message", i, change.After)
		}
		for _, name := range change.Allowed {
			if !named[name] {
				return fmt.Errorf("agentloop: tool change %d allows tool %q, which the call does not offer", i, name)
			}
		}
	}
	if len(req.ToolChanges) == 0 {
		return nil
	}
	kept := req.kept(req.ToolChanges[len(req.ToolChanges)-1])
	switch choice := req.ToolChoice; {
	case choice.Type == ToolChoiceRequired && len(kept) == 0:
		return errors.New("agentloop: the call requires a tool call and its newest tool change keeps no tool")
	case choice.Type == ToolChoiceTool && len(kept) < len(req.Tools) && !slices.Equal(kept, []string{choice.Name}):
		return fmt.Errorf("agentloop: the call's tool choice names tool %q, and its newest tool change keeps %q", choice.Name, kept)
	}
	return nil
}

func providerChoice(model Model, choice ToolChoice) *provider.ToolChoice {
	forced := choice.Type == ToolChoiceRequired || choice.Type == ToolChoiceTool
	switch {
	case forced && refusesForcedToolUse(model.Endpoint.Kind, model.ID):
		return nil
	case choice.Type == ToolChoiceNone:
		return &provider.ToolChoice{Type: provider.ToolChoiceNone}
	case choice.Type == ToolChoiceRequired:
		return &provider.ToolChoice{Type: provider.ToolChoiceRequired}
	case choice.Type == ToolChoiceTool:
		return &provider.ToolChoice{Type: provider.ToolChoiceTool, ToolName: choice.Name}
	}
	return nil
}

func toolSpecs(specs []ToolSpec) (aisdk.ToolSet, error) {
	if len(specs) == 0 {
		return nil, nil
	}
	set := make(aisdk.ToolSet, len(specs))
	for _, t := range specs {
		tool, err := sdkTool(t.Name, t.Description, t.Schema)
		if err != nil {
			return nil, err
		}
		set[t.Name] = tool
	}
	return set, nil
}
