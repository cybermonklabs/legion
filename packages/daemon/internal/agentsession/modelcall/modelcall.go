// Package modelcall makes a turn's model call over agentloop.Call: it tries the routes an agent's
// definition resolves to, in order, records each attempt, and maps a failure to the code its turn
// ends with. It owns the OpenTelemetry span of each model call.
package modelcall

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"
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
// a route whose model cannot render them fails its attempt (Call). StreamLimit and ReplyLimit,
// when set, lower the bytes a reply may stream and keep below the client's own bounds. OnPace
// hears when an attempt waits for its model's token quota (Client.Pacer), OnWait when the provider
// asked for a wait, as a rate limit's retry-after.
type Request struct {
	System          string
	HeadDigest      string
	RefusedHistory  bool
	History         []agentloop.Message
	Input           []agentloop.Message
	Prefix          *agentloop.RequestPrefix
	Tools           []agentloop.ToolSpec
	ToolChoice      agentloop.ToolChoice
	ToolChanges     []agentloop.ToolChange
	OutputTokens    int
	MaxOutputTokens int
	StreamLimit     int64
	ReplyLimit      int
	Time            time.Duration
	OnText          func(delta string) error
	OnWait          func(until time.Time)
	OnPace          func(until time.Time)
}

// Route is one model a call may try: the route the definition resolved to, the agentloop model
// that calls it, from its provider's entry the account it is billed to and its API version, and
// the deployment's entry for the model (vision, image limit, remote compaction).
type Route struct {
	agentdef.Route
	Model               agentloop.Model
	Account, APIVersion string
	credentialScope     string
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
		out[i] = Route{Route: r, Model: model, Account: p.Account, APIVersion: p.APIVersion, Entry: d.Entry(r),
			credentialScope: p.TokenFile}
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
	Route          Route
	Result         agentloop.CallResult
	Err            error
	Code           event.TurnCode
	HistoryRefusal event.HistoryRefusal
	ReplayHead     string
}

// Answered reports whether the attempt brought a usable reply, including a reply whose prose
// was cut at its output bound.
func (a Attempt) Answered() bool {
	return a.Err == nil && a.Code != event.CodeCancelled && (a.Result.Fault == "" || a.Code == event.CodeOutputLimit)
}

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
// the global tracer provider's. Pacer, when set, holds each attempt to its model's token quota.
type Client struct {
	Model            Caller
	Tracer           trace.Tracer
	Session          Session
	CostLimit, Spent float64
	RequirePrice     bool
	Pacer            *Pacer
}

const tracerName = "github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"

// ErrContextWindow is the error of an attempt that was not made: the request's input tokens are
// more than the route's known context window.
var ErrContextWindow = errors.New("the request is larger than this model's context window")

// ErrHistoryNeedsCompaction is recorded without making another provider request.
var ErrHistoryNeedsCompaction = errors.New("the provider already refused this context window; compact it before sending it again")

// Call tries routes in order until one answers, sending each the history build projects for it.
// A history refusal records the rejected prefix before retrying once without opaque items.
// A route whose deployment entry names a context window smaller than inputTokens (0 if unknown)
// is skipped as an attempt
// with ErrContextWindow and the code context_overflow, with no request and no span, and the call
// goes on to the next route. After each attempt, and before the next, it hands the attempt to
// record, so the attempt is in the log before another model is called; an error from build or
// record ends the call with that error, since a driver that lost its lease must call no more. A
// cancelled context ends the call at once. After provider-reported context overflow, only a
// route with a known larger window can try the same request. Other failures fall through.
func (c Client) Call(ctx context.Context, routes []Route, inputTokens int, build func(Route) (Request, error), record func(Attempt) error) (Outcome, error) {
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
	overflowWindow := -1
	var lastOtherCode event.TurnCode
	for i, route := range routes {
		if c.CostLimit > 0 && c.Spent >= c.CostLimit {
			out.Code = event.CodeCostLimit
			return out, nil
		}
		if overflowWindow >= 0 && (overflowWindow == 0 || route.Entry.ContextWindow <= overflowWindow) {
			continue
		}
		window := route.Entry.ContextWindow
		size := inputTokens
		req, err := build(route)
		if err != nil {
			return out, err
		}
		req, images, imagesChanged := routeImages(req, route)
		if window > 0 {
			switch {
			case imagesChanged && size > window:
				size = RequestTokens(req, route.Model.Endpoint.Kind)
			case i > 0 && images > 0:
				size = max(size, RequestTokens(req, route.Model.Endpoint.Kind))
			}
		}
		skip := window > 0 && size > window
		var a Attempt
		if req.RefusedHistory {
			a = Attempt{Route: route, Code: event.CodeHistoryRefused, Err: ErrHistoryNeedsCompaction}
		} else if skip {
			a = Attempt{Route: route, Code: event.CodeContextOverflow,
				Err: fmt.Errorf("%w: about %d input tokens, a window of %d", ErrContextWindow, size, window)}
		} else if (c.RequirePrice || c.CostLimit > 0) && (route.Model.Price.Input <= 0 || route.Model.Price.Output <= 0) {
			a = Attempt{Route: route, Code: event.CodeProviderError,
				Err: errors.New("a model with no input or output price cannot use a turn's dollar budget")}
		} else {
			a = c.attempt(ctx, tracer, call, route, req)
			if a.Code == event.CodeHistoryRefused {
				plain, changed := withoutOpaque(req)
				markHistoryRefusal(&a, changed)
				if changed {
					out.Attempts = append(out.Attempts, a)
					c.Spent += a.Result.Step.Usage.CostUSD
					if record != nil {
						if err := record(a); err != nil {
							return out, err
						}
					}
					if ctx.Err() != nil {
						out.Code = event.CodeCancelled
						return out, nil
					}
					if c.CostLimit > 0 && c.Spent >= c.CostLimit {
						out.Code = event.CodeCostLimit
						return out, nil
					}
					a = c.attempt(ctx, tracer, call, route, plain)
					if a.Code == event.CodeHistoryRefused {
						markHistoryRefusal(&a, false)
					}
				}
			}
			if a.Code == event.CodeContextOverflow {
				overflowWindow = window
			}
		}
		out.Attempts = append(out.Attempts, a)
		c.Spent += a.Result.AttemptUsage().CostUSD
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
		if a.Code != event.CodeContextOverflow {
			lastOtherCode = a.Code
		}
		if a.Code == event.CodeCancelled || a.Code == event.CodeHistoryRefused && !req.RefusedHistory {
			break
		}
	}
	if c.CostLimit > 0 && c.Spent >= c.CostLimit && out.Code != event.CodeCancelled {
		out.Code = event.CodeCostLimit
		return out, nil
	}
	if lastOtherCode != "" {
		out.Code = lastOtherCode
	}
	return out, nil
}

func (c Client) attempt(ctx context.Context, tracer trace.Tracer, call Caller, route Route, req Request) Attempt {
	reservation, err := c.pace(ctx, route, req)
	if err != nil {
		a := Attempt{Route: route, Err: err, ReplayHead: req.HeadDigest}
		a.Code = code(ctx, a)
		return a
	}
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
		Prefix:       req.Prefix,
		Tools:        req.Tools,
		ToolChoice:   req.ToolChoice,
		ToolChanges:  req.ToolChanges,
		OutputTokens: outputBudget(route, req),
		StreamLimit:  lowerBound(req.StreamLimit, maxStreamBytes),
		ReplyLimit:   lowerBound(req.ReplyLimit, maxReplyBytes),
		Time:         req.Time,
		OnText:       req.OnText,
		OnWait:       req.OnWait,
	})
	a := Attempt{Route: route, Result: result, Err: err, ReplayHead: req.HeadDigest}
	a.Code = code(ctx, a)
	u := result.AttemptUsage()
	if err := reservation.Settle(context.WithoutCancel(ctx), u.Input+u.Output+u.CacheRead+u.CacheWrite); err != nil {
		span.RecordError(err)
	}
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

// pace reserves the attempt's estimated tokens, its request's input and output bounds, from its
// model's quota, and waits until the reservation is due, telling req.OnPace when it waits. A caller
// that gives up while it waits settles the reservation with no tokens.
func (c Client) pace(ctx context.Context, route Route, req Request) (Reservation, error) {
	if c.Pacer == nil {
		return Reservation{}, nil
	}
	r, err := c.Pacer.Reserve(ctx, paceKey(route), RequestTokens(req, route.Model.Endpoint.Kind)+outputBudget(route, req))
	if err != nil {
		return Reservation{}, fmt.Errorf("reserve %s's token quota: %w", route.Route, err)
	}
	if r.Until.IsZero() {
		return r, nil
	}
	if req.OnPace != nil {
		req.OnPace(r.Until)
	}
	if err := r.wait(ctx); err != nil {
		return Reservation{}, errors.Join(err, r.Settle(context.WithoutCancel(ctx), 0))
	}
	return r, nil
}

const (
	maxReplyBytes  = 8 << 20
	maxStreamBytes = 64 << 20
)

// lowerBound is limit where it is set and below bound, else bound.
func lowerBound[T int | int64](limit, bound T) T {
	if limit > 0 && limit < bound {
		return limit
	}
	return bound
}

func outputBudget(route Route, req Request) int {
	output := route.Entry.OutputTokens
	if output == 0 {
		output = req.OutputTokens
	}
	switch route.Model.Effort {
	case "none", "off", agentloop.EffortThinkingOff:
	default:
		output += route.Entry.ThinkingTokens
	}
	if req.MaxOutputTokens > 0 {
		output = min(output, req.MaxOutputTokens)
	}
	return output
}

var overflowWords = regexp.MustCompile(`(?i)context (length|window)|maximum context|too many tokens|prompt is too long`)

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
		return event.CodeOutputLimit
	case agentloop.FaultProviderError:
		if r.Status == 400 && overflowWords.MatchString(r.Detail) {
			return event.CodeContextOverflow
		}
		if historyWasRefused(r) {
			return event.CodeHistoryRefused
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

// Usage converts one attempt's priced counts into the durable event form.
func Usage(u agentloop.Usage) event.Usage {
	return event.Usage{Input: u.Input, Output: u.Output, CacheWrite: u.CacheWrite,
		CacheRead: u.CacheRead, Reasoning: u.Reasoning, CostUSD: u.CostUSD, Metered: u.Metered, Estimated: u.Estimated}
}

// ReplyEvent records what held the log up to requestSeq: its reply and raw output, or its fault
// with no reply. An output-limit reply retains prose but never schedules unfinished tool calls.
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
		ReplayScope: a.Route.ReplayScope(),
		ReplayHead:  a.ReplayHead,
		Items:       []event.Item{},
		Usage:       Usage(r.AttemptUsage()),
		Finish:      r.Step.Finish,
	}
	var raw []byte
	if a.Answered() {
		blocks := r.Step.Blocks
		if a.Code == event.CodeOutputLimit {
			body.Finish = string(event.CodeOutputLimit)
			blocks = nil
			for _, b := range r.Step.Blocks {
				if b.Kind == agentloop.TextBlock {
					blocks = append(blocks, b)
				}
			}
		} else if r.FinishRaw == "pause_turn" {
			body.Finish = r.FinishRaw
		}
		body.Items = Items(blocks)
		wire := r.Step.Wire
		if len(wire) == 0 {
			wire = r.Step.Native
		}
		if len(wire) > 0 {
			size := 1 + len(wire)
			for _, item := range wire {
				size += len(item)
			}
			raw = make([]byte, 0, size)
			raw = append(raw, '[')
			for i, item := range wire {
				if i != 0 {
					raw = append(raw, ',')
				}
				raw = append(raw, item...)
			}
			raw = append(raw, ']')
		}
	} else {
		body.Fault = &event.Fault{Detail: failure(a), Status: r.Status, RetryAfterMS: r.RetryAfter.Milliseconds(),
			HistoryRefusal: a.HistoryRefusal}
	}
	ev, err := event.New(event.KindModelReply, event.AuthorDriver, body)
	if err != nil {
		return event.Event{}, err
	}
	ev.Raw = raw
	return ev, nil
}
