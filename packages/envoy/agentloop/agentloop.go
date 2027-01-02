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

type Kind string

const (
	AnthropicMessages Kind = "anthropic-messages"
	OpenAIResponses   Kind = "openai-responses"
	OpenAIChat        Kind = "openai-chat"
	AzureAnthropic    Kind = "azure-anthropic"
	SystemOne         Kind = "systemone"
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

type Endpoint struct {
	Kind       Kind
	BaseURL    string
	Query      url.Values
	Deployment string
	Token      func(context.Context) (string, error)
}

type Price struct{ Input, Output, CacheWrite, CacheRead, WebSearch float64 }

func (p Price) cost(u Usage) float64 {
	return perMillion(u.Input, p.Input) + perMillion(u.Output, p.Output) +
		perMillion(u.CacheWrite, p.CacheWrite) + perMillion(u.CacheRead, p.CacheRead) + float64(u.WebSearch)*p.WebSearch
}

func perMillion(tokens int, price float64) float64 {
	return float64(tokens) * price * 1e-6
}

type Model struct {
	Endpoint   Endpoint
	ID, Effort string
	Price      Price

	ToolChanges bool
}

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

type Bounds struct {
	Time                time.Duration
	Calls, OutputTokens int
}

type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
	WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)
}

type Role string

const (
	User      Role = "user"
	Assistant Role = "assistant"
	ToolRole  Role = "tool"
)

type BlockKind string

const (
	TextBlock      BlockKind = "text"
	ThinkingBlock  BlockKind = "thinking"
	ReasoningBlock BlockKind = "reasoning"
	// CompactionBlock is a provider's compacted conversation, for replay only to the
	// same API kind and model.
	CompactionBlock BlockKind = "compaction"
	ToolCallBlock   BlockKind = "tool_call"
	ToolResultBlock BlockKind = "tool_result"
	ImageBlock      BlockKind = "image"
)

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
	// Raw is the whole Anthropic compaction block, including its signed fields.
	Raw json.RawMessage
	// Pieces is the rest of a TextBlock's text after Text, its pieces one after another: a long
	// text made of strings the caller holds anyway, such as a summary's transcript of a
	// conversation, given without writing it out whole. The newest message of an Anthropic Call
	// with a Prefix sends a user text given as valid UTF-8 pieces by reference: the transport
	// encodes each piece as it reads the request (spliceNewest). Everywhere else the text is
	// written out whole for the SDK. The bytes sent are the same either way.
	Pieces []string
}

type Message struct {
	Role   Role
	Blocks []Block
}

type ToolCall struct {
	Index int
	ID    string
	Input json.RawMessage
}

type Tool struct {
	Name, Description string
	Schema            json.RawMessage
	Run               func(ctx context.Context, call ToolCall) (output string, isError bool)
}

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

type CallOneOf struct {
	Sentence string
	Tools    []string
}

func (c CallOneOf) Error() string { return c.Sentence }

type Usage struct {
	Input, Output, CacheWrite, CacheRead, Reasoning int
	WebSearch                                       int
	ReasoningReported                               bool
	CostUSD                                         float64
	Metered                                         bool
	Estimated                                       bool
}

type Step struct {
	Blocks     []Block
	Native     []json.RawMessage
	Wire       []json.RawMessage
	Usage      Usage
	Finish     string
	Model      string
	AskedAgain string
	Dropped    bool
}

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

type Fault string

const (
	FaultTime          Fault = "time"
	FaultCalls         Fault = "calls"
	FaultLength        Fault = "length"
	FaultRefusal       Fault = "refusal"
	FaultContentFilter Fault = "content_filter"
	FaultMalformed     Fault = "malformed"
	FaultProviderError Fault = "provider_error"
	FaultTooLarge      Fault = "too_large"
)
