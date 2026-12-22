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
	// Model is the model to call and the endpoint to call it at.
	Model Model
	// System is the system prompt.
	System string
	// History is the conversation the caller sent before, the stable part marked for caching,
	// and Input the messages added since: the cache marks fall as on a Run's first call (doc.go,
	// "Cache marks"), the newest message's on the last of Input, or on the history's last
	// message where Input is empty.
	History []Message
	Input   []Message
	// Tools are the tools the model is offered, each named once, and ToolChoice what it may or
	// must do with them (doc.go, "One call").
	Tools      []ToolSpec
	ToolChoice ToolChoice
	// ToolChanges limit the tools the model may call from a point in the conversation on,
	// without changing Tools (ToolChange; doc.go, "Fewer tools").
	ToolChanges []ToolChange
	// Compact asks for provider compaction instead of a normal reply.
	Compact *CompactRequest
	// Final is the JSON schema the reply must be exactly one object of, held to the strict subset
	// as a Run's Final is, and read back as CallResult.Value where the reply calls no tool. On
	// anthropic-messages and azure-anthropic a call that offers the model a tool carries no
	// schema (doc.go, "The structured reply"). A nil Final asks for free text.
	Final json.RawMessage
	// NoCache turns this package's cache marks off, as on a Run.
	NoCache bool
	// OutputTokens is the most tokens the reply may hold, and Time the bound of the whole call,
	// its one retry included. Both are required except that a Responses compaction may leave
	// OutputTokens unset. If specified there it must be at least OpenAICompactionMinOutputTokens.
	OutputTokens int
	Time         time.Duration
	// StreamLimit is the most bytes of the response the call reads, and ReplyLimit the most
	// bytes of the reply it builds, as on a Run; zero sets no limit.
	StreamLimit int64
	ReplyLimit  int
	// OnText is given the reply's prose as it streams, and OnWait each wait the call makes itself
	// on a 429, as on a Run. A nil callback is not called. An error or a panic from OnText ends
	// the call, and Call returns it.
	OnText func(delta string) error
	OnWait func(until time.Time)
	// Log takes the warning for a Final schema that could not be put back in Final's order. A nil
	// Log logs to slog.Default().
	Log *slog.Logger
	// Clock is the time the call's waits run on. A nil Clock is the wall clock.
	Clock Clock

	// base is the transport the call goes out through: http.DefaultTransport where nil, as every
	// caller outside this package leaves it.
	base http.RoundTripper
}

// CallResult is the outcome of one Call. A reply the provider sent whole is in Step, and so it is
// on no fault and on FaultLength, FaultRefusal, FaultMalformed and a FaultContentFilter the
// provider stopped the reply for; on every other fault, a stream that broke, a call that never
// answered, a response or a reply past its limit, a call past its time, Step is zero and
// FinishRaw empty, so a caller saves nothing of a reply it does not hold whole.
type CallResult struct {
	// Step is the reply: its blocks in the order the model produced them, each tool call unrun,
	// a call the SDK refused (an unknown tool, input that is no JSON or does not fit the tool's
	// schema) with its error result after the calls; the provider's own output items (Native);
	// its usage, priced; its finish reason; and the model that served it.
	Step Step
	// Value is the object the reply was required to be, where CallRequest.Final asked for one and
	// the reply called no tool.
	Value json.RawMessage
	// FinishRaw is the provider's own word for why the reply ended, which tells apart what Finish
	// reads alike: Anthropic's max_tokens from model_context_window_exceeded, its compaction stop
	// and its pause_turn. It is empty where the provider names none, as openai-responses names
	// none for a response it completed.
	FinishRaw string
	// Fault is why the call ended short of a reply, Detail what happened, Status the HTTP error
	// status of the call's final attempt, and RetryAfter the wait the provider named before the
	// call is made again, each as on a Run's Result. A call whose reply calls a tool has no fault.
	Fault      Fault
	Detail     string
	Status     int
	RetryAfter time.Duration
}

// Call makes one model call and runs no tool: the model is offered Tools, and every tool call it
// makes comes back in the Step unrun (doc.go, "One call"). Every outcome of the call is a
// CallResult: the reply, or a Fault saying why the call ended short of one. The error is for a
// request Call cannot make at all, for the caller's context ending, and for an OnText that
// returned an error or panicked; the CallResult is then zero.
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
	c, err := newCaller(callSpec{
		model: req.Model, system: req.System, history: req.History, input: req.Input,
		noCache: req.NoCache, final: req.Final, outputTokens: req.OutputTokens, time: req.Time,
		streamLimit: req.StreamLimit, replyLimit: req.ReplyLimit,
		onText: req.OnText, onWait: req.OnWait, log: req.Log, clock: req.Clock, base: req.base, single: true,
		places: len(plan.systems) > 0, compact: req.Compact,
	})
	if err != nil {
		return CallResult{}, err
	}
	c.transport.compactionDropsChoice = forced
	// The newest message takes the fourth mark, as a Run's first call gives it (run.prepareStep).
	if c.marksNewest(req.NoCache, c.messages) {
		markCache(c.messages, len(c.messages)-1)
	}
	// After the marks, so that the newest message's mark falls on the user turn, never on a tool
	// change's system message.
	if c.messages, c.transport.tools, err = plan.place(c.messages, c.at); err != nil {
		return CallResult{}, err
	}
	tools, err := toolSpecs(req.Tools)
	if err != nil {
		return CallResult{}, err
	}
	opts := c.callOptions(tools, providerChoice(req.Model, plan.choice))

	callCtx, cancel := c.clock.WithTimeout(ctx, req.Time)
	defer cancel()
	c.cancel = cancel
	stream := aisdk.StreamText(callCtx, c.model, opts...)
	c.drain(stream)
	result := c.result()
	end, err := c.ended(ctx, callCtx, stream, len(result.Steps) > 0, "call", req.Time)
	if err != nil {
		return CallResult{}, err
	}
	if end.fault != "" {
		return CallResult{Fault: end.fault, Detail: end.detail, Status: end.status, RetryAfter: end.retryAfter}, nil
	}
	return c.callResult(result, stream, req), nil
}

// callOptions adds options for one call without writing into the caller's shared options.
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

// callResult reads the one model call of a stream that ended on no fault of its own into a
// CallResult: the fault its reply ended on, if any, and the object the reply is where the call
// asked for one. A reply that ended in an error, or whose chunks could not be read, is no reply.
// So is one the stream ended with output but no finish reason, which the SDK marks Other with no
// raw reason, as an openai-responses stream that ends cleanly before response.completed does: the
// reply may be cut anywhere. Anthropic's compaction stop, which is Other too, names its raw reason.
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

// validate checks the request's bounds and model (callable). It requires unique tool names
// and a known tool choice: ToolChoiceTool names an offered tool, and ToolChoiceRequired needs
// at least one offered tool. Tool changes follow messages in order and allow only offered tools.
// A forced choice must fit the newest change: ToolChoiceRequired needs a tool it keeps, and
// ToolChoiceTool names the one tool it keeps or the change keeps every tool.
//
// Compaction is accepted on openai-responses, anthropic-messages and azure-anthropic.
// An openai-responses compaction may leave OutputTokens unset. If set, it must be at
// least 20,000 (OpenAICompactionMinOutputTokens).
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

// providerChoice is choice as the SDK sends it to model: none where the choice is auto, which the
// provider takes as its default. A model that answers a forced choice with a 400
// (refusesForcedToolUse) is sent the default choice: for ToolChoiceRequired the model may then call
// any tool or none, and a ToolChoiceTool reaches here only with the withdrawal of every other tool
// that toolPlan adds, so the tools array is the same either way.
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

// toolSpecs is the tools a Call offers as the SDK offers them, each with no Execute, which the
// SDK takes as a tool whose calls go back to the caller unrun; nil where the call offers none. A
// schema the SDK refuses is a call the caller cannot make, and is reported before the model call.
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
