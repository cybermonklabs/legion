package agentloop

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Kind is the wire protocol an endpoint speaks. It picks the provider a call is made through
// and, with it, the header the endpoint's token is sent in.
type Kind string

// The protocols this package speaks. The first four are Run's and Call's; SystemOne is Decide's.
const (
	// AnthropicMessages is Anthropic's Messages API, directly or through a gateway that
	// serves its shape.
	AnthropicMessages Kind = "anthropic-messages"
	// OpenAIResponses is OpenAI's Responses API.
	OpenAIResponses Kind = "openai-responses"
	// OpenAIChat is the Chat Completions shape, which serves both an OpenAI-compatible
	// gateway and the Azure endpoints.
	OpenAIChat Kind = "openai-chat"
	// AzureAnthropic is Claude on Azure Foundry, addressed by a canonical model id and a
	// deployment name.
	AzureAnthropic Kind = "azure-anthropic"
	// SystemOne is the System One decision API, which Decide calls and Run does not serve.
	SystemOne Kind = "systemone"
)

func anthropicKind(kind Kind) bool {
	return kind == AnthropicMessages || kind == AzureAnthropic
}

func refusesForcedToolUse(kind Kind, modelID string) bool {
	if !anthropicKind(kind) {
		return false
	}
	for _, version := range forcedToolUseRefused {
		at, end := strings.Index(modelID, version), 0
		if end = at + len(version); at >= 0 && (end == len(modelID) || modelID[end] < '0' || modelID[end] > '9') {
			return true
		}
	}
	return false
}

var forcedToolUseRefused = []string{
	"claude-opus-5-5", "claude-sonnet-5-5",
	"claude-fable-5-1", "claude-fable-5-2", "claude-mythos-5-1", "claude-mythos-5-2",
}

// Endpoint is where a model is called and how that call is authorized. Every part of it comes
// from the caller; this package reads nothing of it from the environment.
type Endpoint struct {
	Kind       Kind
	BaseURL    string
	Query      url.Values
	Deployment string
	Token      func(context.Context) (string, error)
}

// Price is what a model charges, in USD per million tokens, for prompt tokens, reply tokens, a
// cache write and a cache read. A zero Price leaves every CostUSD at zero.
type Price struct{ Input, Output, CacheWrite, CacheRead float64 }

func (p Price) cost(u Usage) float64 {
	return perMillion(u.Input, p.Input) + perMillion(u.Output, p.Output) +
		perMillion(u.CacheWrite, p.CacheWrite) + perMillion(u.CacheRead, p.CacheRead)
}

func perMillion(tokens int, price float64) float64 {
	return float64(tokens) * price * 1e-6
}

// Model is one model at one endpoint, with what it charges.
type Model struct {
	Endpoint   Endpoint
	ID, Effort string
	Price      Price

	// ToolChanges permits Anthropic inline tool changes or OpenAI allowed tools for this deployment.
	ToolChanges bool
}

// EffortThinkingOff asks a model for no thinking and leaves the rest of its reply at the
// provider's default effort: on the Messages API thinking disabled with no output_config effort,
// where "off" sends effort low beside it; on an OpenAI API it is "none", as "off" is.
const EffortThinkingOff = "thinking-off"

func (m Model) validate() error {
	switch {
	case m.Endpoint.Token == nil:
		return errors.New("agentloop: the request's endpoint reads no token")
	case m.ID == "":
		return errors.New("agentloop: the request names no model")
	}
	return nil
}

// Bounds are the limits of one run. Reaching one ends the run with a Fault rather than an error,
// so what the run already produced and already spent is still reported.
type Bounds struct {
	Time                time.Duration
	Calls, OutputTokens int
}

// Clock is the time a run reads and waits on: its Bounds.Time, the transport's one retry pause,
// and the reading of a wait an endpoint names. It is the part of the module's clock
// (internal/clock) a run needs, in the standard library's types alone, so the wall clock, the
// module's fake (clocktest.Fake) and a caller's own clock outside the module all fit it.
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
	WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)
}

// Role is whose turn a message is.
type Role string

// The roles a message may be.
const (
	// User is a turn from the caller's side of the conversation.
	User Role = "user"
	// Assistant is a turn the model produced.
	Assistant Role = "assistant"
	// ToolRole is a turn carrying the results of the tools the model asked for. It is named
	// ToolRole because Tool is already the type of a registered tool.
	ToolRole Role = "tool"
)

// BlockKind is what one block of a message holds.
type BlockKind string

// The kinds of block a message may hold.
const (
	// TextBlock is prose.
	TextBlock BlockKind = "text"
	// ThinkingBlock is Anthropic's thinking, summarized for display, with the signature or
	// the redacted payload that must be replayed with it.
	ThinkingBlock BlockKind = "thinking"
	// ReasoningBlock is an OpenAI reasoning item, with the id and encrypted content that
	// must be replayed with it.
	ReasoningBlock BlockKind = "reasoning"
	// ToolCallBlock is the model asking for one tool call.
	ToolCallBlock BlockKind = "tool_call"
	// ToolResultBlock is what a tool answered that call with.
	ToolResultBlock BlockKind = "tool_result"
	// ImageBlock is an image, in a user message or inside a tool result.
	ImageBlock BlockKind = "image"
)

// Block is one part of a message. Kind says which of the fields below carry meaning; the rest
// are zero. A block holds everything a provider needs to be given the turn back, so a
// conversation replayed through this package reaches the provider as it left it.
type Block struct {
	Kind                      BlockKind
	Text, Signature, Redacted string
	ToolCallID, Name          string
	Input                     json.RawMessage
	IsError                   bool
	ItemID, Encrypted         string
	MediaType, Data           string
	Content                   []Block
	Phase                     string
}

// Message is one turn of a conversation.
type Message struct {
	Role   Role
	Blocks []Block
}

// ToolCall is one call of one tool, as the tool's Run is given it.
type ToolCall struct {
	Index int
	ID    string
	Input json.RawMessage
}

// Tool is a tool the model may call. How much work the tool will do before it refuses is its
// own Run's business; Bounds.Calls bounds model calls, not tool calls.
type Tool struct {
	Name, Description string
	Schema            json.RawMessage
	Run               func(ctx context.Context, call ToolCall) (output string, isError bool)
}

// Request is one run of the loop: what to call, what to send it, what it may do and who hears
// about it as it happens.
type Request struct {
	Model            Model
	System           string
	History          []Message
	Input            []Message
	NoCache          bool
	CacheSystem      bool
	Session          string
	Tools            []Tool
	Bounds           Bounds
	StreamLimit      int64
	ReplyLimit       int
	FirstToolIndex   int
	Final            json.RawMessage
	Check            func(value json.RawMessage) error
	AskAgain         int
	LastCall         string
	CallAgainWhenCut int
	OnText           func(delta string) error
	OnPartial        func(call int, snapshot json.RawMessage) error
	OnStep           func(Step) error
	OnWait           func(until time.Time)
	Log              *slog.Logger
	Clock            Clock

	base http.RoundTripper
}

// CallOneOf is a Check refusal that names the tools the call answering it must call one of:
// Sentence is what the run sends the model, as any refusal's text is, and Tools the names of
// tools of Request.Tools, in the order they are given. It is an error whose text is Sentence.
type CallOneOf struct {
	Sentence string
	Tools    []string
}

func (c CallOneOf) Error() string { return c.Sentence }

// Usage is what one model call, or a whole run, consumed and what it cost.
type Usage struct {
	Input, Output, CacheWrite, CacheRead, Reasoning int
	ReasoningReported                               bool
	CostUSD                                         float64
	Metered                                         bool
	// Estimated is true if any count was estimated. Metered can also be true if the provider
	// supplied counts for part of this usage.
	Estimated bool
}

// Step is one model call and what came back from it.
type Step struct {
	Blocks []Block
	// Native holds provider-native output: Responses items, decoded Anthropic content
	// blocks, or the original JSON chunks of a Chat Call.
	Native []json.RawMessage
	// Wire holds the original Anthropic JSON chunks of a Call, before block assembly.
	Wire       []json.RawMessage
	Usage      Usage
	Finish     string
	Model      string
	AskedAgain string
	Dropped    bool
}

// Result is the outcome of a run, and every outcome is one: a run that ends on a fault, on its
// context ending or on a callback's error still reports every step that finished and what those
// steps spent. A call cut off in flight reports none of its own tokens, since a call's usage is
// read only when the call finishes.
type Result struct {
	Text       string
	Value      json.RawMessage
	Steps      []Step
	Usage      Usage
	Fault      Fault
	Detail     string
	Status     int
	RetryAfter time.Duration
}

// Fault is why a run ended short of an answer. A caller that publishes a reason of its own maps
// these at its own boundary.
type Fault string

// The ways a run ends short of an answer.
const (
	// FaultTime is Bounds.Time spent.
	FaultTime Fault = "time"
	// FaultCalls is the run's model calls spent without an answer: its last call, the last
	// Bounds.Calls allows or the one after a dropped reply out of form, still called a tool.
	FaultCalls Fault = "calls"
	// FaultLength is a reply the provider cut at the output token limit that the run did
	// not make again (Request.CallAgainWhenCut).
	FaultLength Fault = "length"
	// FaultRefusal is the model refusing to answer.
	FaultRefusal Fault = "refusal"
	// FaultContentFilter is the provider's content filter refusing the call for what it holds:
	// an error status whose body names the content filter, for a prompt the filter blocked, or
	// a reply the provider stopped for content.
	FaultContentFilter Fault = "content_filter"
	// FaultMalformed is a last reply that is not exactly one object of Request.Final.
	FaultMalformed Fault = "malformed"
	// FaultProviderError is the provider failing: an error status that the one retry did
	// not clear, or a stream that broke after its first byte.
	FaultProviderError Fault = "provider_error"
	// FaultTooLarge is a model call whose response passed Request.StreamLimit, or whose reply
	// passed Request.ReplyLimit, and was cut there.
	FaultTooLarge Fault = "too_large"
)
