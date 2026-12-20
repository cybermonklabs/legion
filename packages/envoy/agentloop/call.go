package agentloop

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"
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
	// and Input the messages added since, as on a Run.
	History []Message
	Input   []Message
	// Tools are the tools the model is offered, and ToolChoice what it may or must do with them.
	Tools      []ToolSpec
	ToolChoice ToolChoice
	// Final is the JSON schema the reply must be exactly one object of, where the caller asks
	// for one; a nil Final asks for free text.
	Final json.RawMessage
	// NoCache turns this package's cache marks off, as on a Run.
	NoCache bool
	// OutputTokens is the most tokens the reply may hold, and Time the bound of the whole call,
	// its one retry included.
	OutputTokens int
	Time         time.Duration
	// StreamLimit is the most bytes of the response the call reads, and ReplyLimit the most
	// bytes of the reply it builds; zero sets no limit.
	StreamLimit int64
	ReplyLimit  int
	// OnText is given the reply's prose as it streams, and OnWait each wait the call makes itself
	// on a 429. A nil callback is not called.
	OnText func(delta string) error
	OnWait func(until time.Time)
	// Log takes the warning for a Final schema that could not be put back in Final's order. A nil
	// Log logs to slog.Default().
	Log *slog.Logger
	// Clock is the time the call's waits run on. A nil Clock is the wall clock.
	Clock Clock

	// base is the transport the call goes out through: http.DefaultTransport where nil.
	base http.RoundTripper
}

// CallResult is the outcome of one Call.
type CallResult struct {
	// Step is the reply, its tool calls unrun, with the provider's own output items (Native),
	// its usage, its finish reason and the model that served it.
	Step Step
	// Value is the object the reply was required to be, where CallRequest.Final asked for one.
	Value json.RawMessage
	// FinishRaw is the provider's own word for why the reply ended.
	FinishRaw string
	// Fault is why the call ended short of a reply, Detail what happened, Status the HTTP error
	// status of the call's final attempt, and RetryAfter the wait the provider named before the
	// call is made again, as on a Run's Result.
	Fault      Fault
	Detail     string
	Status     int
	RetryAfter time.Duration
}

// Call makes one model call and runs no tool: the model is offered Tools, and every tool call it
// makes comes back in the Step unrun.
func Call(ctx context.Context, req CallRequest) (CallResult, error) {
	return CallResult{}, errors.New("agentloop: Call is not built yet")
}
