// Package modelcall makes a turn's model call over agentloop.Call: it tries the routes an agent's
// definition resolves to, in order, records each attempt, and maps a failure to the code its turn
// ends with. It owns the OpenTelemetry span of each model call.
package modelcall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"
	// A definition's providers speak anthropic-messages and openai-responses, whose SDKs this
	// registers (agentloop/doc.go).
	_ "github.com/sjawhar/envoy/agentloop/protocols"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

// Request is what one model call sends to one route: History is the previous request's messages in
// this window and Input what was added since, so the provider's cache mark falls where the previous
// request wrote its entry. ToolChanges limit the tools the model may call without changing Tools;
// a route whose model cannot render them fails its attempt (Call).
type Request struct {
	System       string
	History      []agentloop.Message
	Input        []agentloop.Message
	Tools        []agentloop.ToolSpec
	ToolChoice   agentloop.ToolChoice
	ToolChanges  []agentloop.ToolChange
	OutputTokens int
	// Time bounds each attempt, its one retry included.
	Time time.Duration
	// OnText is given the reply's prose as it streams, for the co-located mode's clients. An
	// attempt that fails after streaming text is recorded with no items.
	OnText func(delta string) error
	// OnWait is given each wait the call makes itself on a rate limit, until the time it calls
	// again.
	OnWait func(until time.Time)
}

// Route is one model a call may try: the route the definition resolved to, the agentloop model
// that calls it, from its provider's entry the account it is billed to and its API version, and
// the deployment's entry for the model (vision, image limit, remote compaction).
type Route struct {
	agentdef.Route
	Model               agentloop.Model
	Account, APIVersion string
	Entry               agentdef.ModelEntry
}

// Routes is each of the definition's routes with the deployment's model for it.
func Routes(d agentdef.Deployment, def agentdef.Definition) ([]Route, error) {
	resolved, err := d.Resolve(def)
	if err != nil {
		return nil, err
	}
	out := make([]Route, len(resolved))
	for i, r := range resolved {
		model, err := d.Model(r)
		if err != nil {
			return nil, err
		}
		p := d.Providers[r.Provider]
		out[i] = Route{Route: r, Model: model, Account: p.Account, APIVersion: p.APIVersion, Entry: d.Entry(r)}
	}
	return out, nil
}

// Session names the session a call is made for, on its span.
type Session struct {
	ID, Root uuid.UUID
	Agent    string
}

// Attempt is one route tried: its result, or the error that kept the call from being made, and the
// code the turn would end with if this were the last attempt (empty for a reply).
type Attempt struct {
	Route  Route
	Result agentloop.CallResult
	Err    error
	Code   event.TurnCode
}

// Answered reports whether the attempt brought a reply.
func (a Attempt) Answered() bool { return a.Err == nil && a.Result.Fault == "" }

// ServedModel is the model the provider says served the call, else the model asked for.
func (a Attempt) ServedModel() string {
	if a.Result.Step.Model != "" {
		return a.Result.Step.Model
	}
	return a.Route.Model.ID
}

// Outcome is a call over its routes: every attempt in order, the one that answered (nil for
// none), and the turn code when none answered.
type Outcome struct {
	Attempts []Attempt
	Answer   *Attempt
	Code     event.TurnCode
}

// Caller makes one model call; agentloop.Call in production.
type Caller func(context.Context, agentloop.CallRequest) (agentloop.CallResult, error)

// Client makes a session's model calls. A nil Model calls agentloop.Call, and a nil Tracer takes
// the global tracer provider's.
type Client struct {
	Model   Caller
	Tracer  trace.Tracer
	Session Session
}

const tracerName = "github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"

// ErrContextWindow is the error of an attempt that was not made: the request's input tokens are
// more than the route's known context window.
var ErrContextWindow = errors.New("the request is larger than this model's context window")

// RouteRequestTokens estimates an assembled request after applying the route's image limits.
func RouteRequestTokens(req Request, route Route) int {
	req, _, _ = routeImages(req, route)
	return RequestTokens(req, route.Model.Endpoint.Kind)
}

// Call tries routes in order until one answers. A reply's opaque items go only to the provider,
// API kind and model that wrote them, so build renders each route's own request. inputTokens is
// the caller's estimate of the input tokens (0 for unknown). If a route's known window is too
// small, it records ErrContextWindow and context_overflow without a request or span, then tries
// the next route. A build error also records an attempt without sending a request. Each attempt
// is recorded before the next route is called. A record error ends the call because a driver
// that lost its lease must call no more. A provider's context overflow or a cancelled context
// ends the call at once: another model would not fit either, or nobody waits for the reply.
// Refusals, provider failures and requests a route cannot render (such as unsupported tool
// changes) fall through to the next route. If no route answers, the last attempt supplies the
// turn code.
// buildErrors holds consecutive preflight failures from the start of routes. They are replayed
// in order before applying context-window checks, which use the first buildable request's size.
func (c Client) Call(ctx context.Context, routes []Route, inputTokens int, build func(Route) (Request, error), record func(Attempt) error, buildErrors ...error) (Outcome, error) {
	if len(routes) == 0 {
		return Outcome{}, errors.New("modelcall: no route to call")
	}
	call := c.Model
	if call == nil {
		call = agentloop.Call
	}
	tracer := c.Tracer
	if tracer == nil {
		tracer = otel.Tracer(tracerName)
	}
	var out Outcome
	for i, route := range routes {
		var req Request
		var buildErr error
		if i < len(buildErrors) {
			buildErr = buildErrors[i]
		} else if ctx.Err() == nil {
			req, buildErr = build(route)
		}
		var a Attempt
		if buildErr != nil {
			a = Attempt{Route: route, Err: fmt.Errorf("build the request: %w", buildErr)}
			a.Code = code(ctx, a)
		} else if err := ctx.Err(); err != nil {
			a = Attempt{Route: route, Err: err, Code: event.CodeCancelled}
		}
		window, size := route.Entry.ContextWindow, inputTokens
		var images int
		var imagesChanged bool
		if a.Err == nil {
			req, images, imagesChanged = routeImages(req, route)
		}
		if window > 0 && a.Err == nil {
			switch {
			case imagesChanged && size > window:
				// Omitting images can make an otherwise oversized request sendable.
				size = RequestTokens(req, route.Model.Endpoint.Kind)
			case i > 0 && images > 0:
				// The fallback's image cost can raise the estimate, but not erase measured usage.
				size = max(size, RequestTokens(req, route.Model.Endpoint.Kind))
			}
		}
		skip := a.Err == nil && window > 0 && size > window
		if skip {
			a = Attempt{Route: route, Code: event.CodeContextOverflow,
				Err: fmt.Errorf("%w: about %d input tokens, a window of %d", ErrContextWindow, size, window)}
		} else if a.Err == nil {
			a = c.attempt(ctx, tracer, call, route, req)
		}
		out.Attempts = append(out.Attempts, a)
		if record != nil {
			if err := record(a); err != nil {
				return out, err
			}
		}
		if a.Answered() {
			out.Answer = &out.Attempts[len(out.Attempts)-1]
			out.Code = ""
			return out, nil
		}
		out.Code = a.Code
		if !skip && (a.Code == event.CodeContextOverflow || a.Code == event.CodeCancelled) {
			break
		}
	}
	return out, nil
}

func (c Client) attempt(ctx context.Context, tracer trace.Tracer, call Caller, route Route, req Request) Attempt {
	ctx, span := tracer.Start(ctx, "chat "+route.Model.ID, trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			attribute.String("gen_ai.operation.name", "chat"),
			attribute.String("gen_ai.provider.name", route.Provider),
			attribute.String("gen_ai.request.model", route.Model.ID),
			attribute.String("legion.session.id", c.Session.ID.String()),
			attribute.String("legion.session.root_id", c.Session.Root.String()),
			attribute.String("legion.agent", c.Session.Agent),
			attribute.String("legion.model.route", route.String()),
			attribute.String("legion.account", route.Account),
		))
	defer span.End()
	result, err := call(ctx, agentloop.CallRequest{
		Model:        route.Model,
		System:       req.System,
		History:      req.History,
		Input:        req.Input,
		Tools:        req.Tools,
		ToolChoice:   req.ToolChoice,
		ToolChanges:  req.ToolChanges,
		OutputTokens: req.OutputTokens,
		Time:         req.Time,
		OnText:       req.OnText,
		OnWait:       req.OnWait,
	})
	a := Attempt{Route: route, Result: result, Err: err}
	a.Code = code(ctx, a)
	u := result.Step.Usage
	span.SetAttributes(
		attribute.String("gen_ai.response.model", a.ServedModel()),
		attribute.Int("gen_ai.usage.input_tokens", u.Input),
		attribute.Int("gen_ai.usage.output_tokens", u.Output),
		attribute.Int("gen_ai.usage.cache_read.input_tokens", u.CacheRead),
		attribute.Int("gen_ai.usage.cache_creation.input_tokens", u.CacheWrite),
	)
	if !a.Answered() {
		span.SetAttributes(attribute.String("error.type", string(a.Code)))
		span.SetStatus(codes.Error, failure(a))
	}
	return a
}

// overflowWords are the ways providers phrase a context-window overflow in a 400, as the model
// SDK's own fallback decider reads them (ai-sdk fallback.contextLengthSignal).
var overflowWords = regexp.MustCompile(`(?i)context (length|window)|maximum context|too many tokens|prompt is too long`)

// code maps an attempt that brought no reply to its turn code.
func code(ctx context.Context, a Attempt) event.TurnCode {
	if ctx.Err() != nil || errors.Is(a.Err, context.Canceled) {
		return event.CodeCancelled
	}
	if a.Err != nil {
		return event.CodeProviderError
	}
	r := a.Result
	switch r.Fault {
	case "":
		return ""
	case agentloop.FaultLength:
		if r.FinishRaw == "model_context_window_exceeded" {
			return event.CodeContextOverflow
		}
	case agentloop.FaultProviderError:
		if r.Status == 400 && overflowWords.MatchString(r.Detail) {
			return event.CodeContextOverflow
		}
	case agentloop.FaultRefusal, agentloop.FaultContentFilter:
		return event.CodeModelRefused
	}
	return event.CodeProviderError
}

func failure(a Attempt) string {
	if a.Err != nil {
		return a.Err.Error()
	}
	return fmt.Sprintf("%s: %s", a.Result.Fault, a.Result.Detail)
}

// RecordedUsage maps provider token counts and cost to the persisted event schema.
func RecordedUsage(u agentloop.Usage) event.Usage {
	return event.Usage{
		Input: u.Input, Output: u.Output, CacheWrite: u.CacheWrite, CacheRead: u.CacheRead,
		Reasoning: u.Reasoning, CostUSD: u.CostUSD, Metered: u.Metered,
	}
}

// ReplyEvent is the model_reply event that records attempt a of a turn's step, whose request held
// the log up to requestSeq: its items and raw provider output when it answered, and its fault, with
// no items, when it did not, so no partial reply is saved. Its model is the route's model id, the
// one the definition lists and the key a reply is replayed by, and its served model the one the
// provider says served the call.
func ReplyEvent(turn, step int, requestSeq int64, a Attempt) (event.Event, error) {
	r := a.Result
	body := event.ModelReply{
		RequestSeq:  requestSeq,
		Turn:        turn,
		Step:        step,
		Provider:    a.Route.Provider,
		API:         string(a.Route.Model.Endpoint.Kind),
		Model:       a.Route.Model.ID,
		ServedModel: a.ServedModel(),
		APIVersion:  a.Route.APIVersion,
		Items:       []event.Item{},
		Usage:       RecordedUsage(r.Step.Usage),
		Finish:      r.Step.Finish,
	}
	var raw []byte
	if a.Answered() {
		body.Items = Items(r.Step.Blocks)
		if len(r.Step.Native) > 0 {
			var err error
			if raw, err = json.Marshal(r.Step.Native); err != nil {
				return event.Event{}, err
			}
		}
	} else {
		body.Fault = &event.Fault{Detail: failure(a), Status: r.Status, RetryAfterMS: r.RetryAfter.Milliseconds()}
	}
	ev, err := event.New(event.KindModelReply, event.AuthorDriver, body)
	if err != nil {
		return event.Event{}, err
	}
	ev.Raw = raw
	return ev, nil
}
