package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const dispatchEndpointsEnv = "ENVOY_DISPATCH_ENDPOINTS"

const (
	dispatchEndpointRequestsMetric = "envoy_dispatch_endpoint_requests_total"
	dispatchEndpointSecondsMetric  = "envoy_dispatch_endpoint_duration_seconds"
)

const dispatchEndpointsInFlight = 64

// dispatchEndpointsRenewInterval is how long a subscription that the server refused stays away: a
// static user's connection may never reconnect, so nothing else would bring it back.
const dispatchEndpointsRenewInterval = 5 * time.Second

// dispatchEndpointDropped counts a request whose reply subject is not Dispatch's. It is answered
// nothing, so it is no outcome of the contract.
const dispatchEndpointDropped = "dropped"

var dispatchEndpointOutcomes = map[string][]string{
	native.DispatchEndpointInterestsList:     {listenerwire.DispatchOutcomeInterests},
	native.DispatchEndpointInterestsUnfollow: {listenerwire.DispatchOutcomeRemoved},
	native.DispatchEndpointSendsResolve: {
		listenerwire.DispatchOutcomeConnected, listenerwire.DispatchOutcomeNoReceiver, listenerwire.DispatchOutcomeStopped,
		listenerwire.DispatchOutcomeHandedOff, listenerwire.DispatchOutcomeUnknown, listenerwire.DispatchOutcomeRefused,
		listenerwire.DispatchOutcomeOutsideProjects, listenerwire.DispatchOutcomeSession,
		listenerwire.DispatchOutcomeRegistration, listenerwire.DispatchOutcomeOwner, listenerwire.DispatchOutcomeNotFound,
	},
	native.DispatchEndpointSessionsSuccessors: {listenerwire.DispatchOutcomeSuccessors},
	native.DispatchEndpointSessionsRoles:      {listenerwire.DispatchOutcomeRoles},
}

type dispatchEndpointSeries struct {
	requests *metrics.Counter
	seconds  *metrics.FixedHistogram
}

func newDispatchEndpointSeries(met *metrics.Registry) dispatchEndpointSeries {
	series := dispatchEndpointSeries{
		requests: met.NewCounter(dispatchEndpointRequestsMetric, "Requests to the endpoints that a listener with "+dispatchEndpointsEnv+"=on serves for Dispatch, by endpoint and outcome: the outcome of the answer, or dropped for a request whose reply subject is not under Dispatch's prefix, which is answered nothing"),
		seconds:  met.NewFixedHistogram(dispatchEndpointSecondsMetric, "Seconds from a request to an endpoint for Dispatch to its answer, by endpoint", metrics.DefaultBuckets, metrics.Label{Name: "endpoint", Values: native.DispatchEndpoints()}),
	}
	for endpoint, outcomes := range dispatchEndpointOutcomes {
		for _, outcome := range slices.Concat(outcomes, []string{listenerwire.DispatchOutcomeBadRequest, listenerwire.DispatchOutcomeUnavailable, dispatchEndpointDropped}) {
			series.requests.Declare(endpointLabels(endpoint, outcome)...)
		}
	}
	return series
}

func endpointLabels(endpoint, outcome string) [][2]string {
	return [][2]string{{"endpoint", endpoint}, {"outcome", outcome}}
}

// dispatchEndpoints serves the five request subjects of the Dispatch whose NATS user this listener
// connects as. Dispatch has checked its caller before it asks, so the grant's queue rows and the
// reply prefix are what keeps every other client away.
type dispatchEndpoints struct {
	d             *listenerDeps
	logger        *logging.Logger
	series        dispatchEndpointSeries
	replies       string
	subjects      map[string]string
	inFlight      chan struct{}
	subscriptions *bus.QueueSubscriptions
	stopRenewing  context.CancelFunc
	renewed       chan struct{}
}

func newDispatchEndpoints(d *listenerDeps, machineID string, series dispatchEndpointSeries, logger *logging.Logger) (*dispatchEndpoints, error) {
	e := &dispatchEndpoints{
		d: d, logger: logger, series: series,
		replies:  natsgrant.DispatchEndpointsReplyPrefix(machineID) + ".",
		subjects: map[string]string{},
		inFlight: make(chan struct{}, dispatchEndpointsInFlight),
		renewed:  make(chan struct{}),
	}
	var subjects []string
	for _, endpoint := range native.DispatchEndpoints() {
		subject, err := native.DispatchEndpointSubject(endpoint, bus.ListenerSpelling(machineID))
		if err != nil {
			return nil, err
		}
		e.subjects[subject] = endpoint
		subjects = append(subjects, subject)
	}
	e.subscriptions = d.client.QueueSubscriptions(bus.DispatchEndpointsQueue, subjects, e.take)
	return e, nil
}

func (e *dispatchEndpoints) start() {
	ctx, cancel := context.WithCancel(context.Background())
	e.stopRenewing = cancel
	go e.keepSubscribed(ctx)
}

func (e *dispatchEndpoints) keepSubscribed(ctx context.Context) {
	defer close(e.renewed)
	ticks := clock.NewTicker(e.d.clk(), dispatchEndpointsRenewInterval, false)
	defer ticks.Stop()
	stood, reported := false, ""
	for {
		changed := e.d.client.ConnectionChanged()
		err := e.subscriptions.Renew()
		if err != nil && err.Error() != reported {
			reported = err.Error()
			e.logger.Warn("listener holds no subscription to an endpoint for Dispatch; it subscribes again",
				slog.Duration("after", dispatchEndpointsRenewInterval), slog.String("error", reported))
		}
		if stands := e.subscriptions.Stand(); stands != stood {
			stood = stands
			if stands {
				reported = ""
				e.logger.Info("listener serves its endpoints for Dispatch")
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-ticks.C():
			ticks.Took()
			ticks.Next()
		}
	}
}

func (e *dispatchEndpoints) serves() bool {
	return e != nil && e.subscriptions.Stand() && e.d.registry.Servable() == nil
}

// stop takes no further request, and returns once those in flight are answered, or ctx ends.
func (e *dispatchEndpoints) stop(ctx context.Context) {
	if e == nil {
		return
	}
	e.stopRenewing()
	if !closedWithin(ctx, e.renewed) {
		return
	}
	e.subscriptions.End(ctx.Done())
	for range cap(e.inFlight) {
		select {
		case e.inFlight <- struct{}{}:
		case <-ctx.Done():
			e.logger.Warn("requests to the endpoints for Dispatch still running at shutdown")
			return
		}
	}
}

// take runs on the subscription's own goroutine, which nats.go gives one request at a time.
func (e *dispatchEndpoints) take(msg *nats.Msg) {
	received, endpoint := time.Now(), e.subjects[msg.Subject]
	if !strings.HasPrefix(msg.Reply, e.replies) {
		e.series.requests.Inc(endpointLabels(endpoint, dispatchEndpointDropped)...)
		e.logger.Warn("listener dropped a request to an endpoint for Dispatch, whose reply subject is not Dispatch's",
			append(newEndpointCall(endpoint, msg.Data).named(), slog.String("reply", msg.Reply))...)
		return
	}
	select {
	case e.inFlight <- struct{}{}:
		go e.serve(msg, received, endpoint)
	default:
		e.answer(msg, received, newEndpointCall(endpoint, msg.Data).unavailable(listenerwire.DispatchUnavailableBusy, errEndpointsBusy))
	}
}

func (e *dispatchEndpoints) serve(msg *nats.Msg, received time.Time, endpoint string) {
	defer func() { <-e.inFlight }()
	call := newEndpointCall(endpoint, msg.Data)
	defer func() {
		if panicked := recover(); panicked != nil {
			// The panic's own text can hold words of the request.
			e.logger.Error("listener panicked on a request to an endpoint for Dispatch",
				append(call.named(), slog.String("panic", fmt.Sprintf("%T", panicked)), slog.String("stack", string(debug.Stack())))...)
			e.answer(msg, received, call.unavailable(listenerwire.DispatchUnavailableFailed, errEndpointPanicked))
		}
	}()
	ctx, cancel := clock.WithShownTimeout(e.d.clk(), context.Background(), listenerSendRequestBudget)
	defer cancel()
	e.answer(msg, received, serveDispatchEndpoint(ctx, e.d, e.logger, call, msg.Data))
}

var (
	errEndpointsBusy       = errors.New("this listener serves as many requests as it takes at once")
	errEndpointPanicked    = errors.New("the listener failed on this request")
	errAnswerTooLarge      = errors.New("the answer is larger than a NATS message may be")
	errUnreadableRequestID = errors.New("the request holds no request_id that reads")
)

func (e *dispatchEndpoints) answer(msg *nats.Msg, received time.Time, call endpointCall) {
	err := respond(msg, call.body)
	if errors.Is(err, nats.ErrMaxPayload) {
		call = call.unavailable(listenerwire.DispatchUnavailableTooLarge, errAnswerTooLarge)
		err = respond(msg, call.body)
	}
	took := time.Since(received)
	e.series.requests.Inc(endpointLabels(call.endpoint, call.outcome)...)
	e.series.seconds.Observe(took.Seconds(), call.endpoint)
	line := append(call.named(), slog.String("outcome", call.outcome), slog.Int64("took_ms", took.Milliseconds()))
	line = appendHeld(line, "reason", call.reason)
	line = appendHeld(line, "error", call.failure)
	if err != nil {
		e.logger.Warn("listener could not answer a request to an endpoint for Dispatch", append(line, slog.String("answer_error", err.Error()))...)
		return
	}
	e.logger.Info("listener answered a request to an endpoint for Dispatch", line...)
}

func respond(msg *nats.Msg, body any) error {
	encoded, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return msg.Respond(encoded)
}

// endpointCall is one request to an endpoint as its log line names it, with its answer.
type endpointCall struct {
	endpoint, requestID, sessionID, asker string

	outcome, reason, failure string
	body                     any
}

func newEndpointCall(endpoint string, request []byte) endpointCall {
	names := listenerwire.ReadDispatchRequestNames(request)
	return endpointCall{endpoint: endpoint, requestID: names.RequestID, sessionID: names.SessionID, asker: names.Asker}
}

func (c endpointCall) named() []slog.Attr {
	line := []slog.Attr{slog.String("endpoint", c.endpoint), slog.String("request_id", c.requestID)}
	return appendHeld(appendHeld(line, "session_id", c.sessionID), "asker", c.asker)
}

func appendHeld(line []slog.Attr, field, text string) []slog.Attr {
	if text == "" {
		return line
	}
	return append(line, slog.String(field, text))
}

func (c endpointCall) with(outcome string, body any) endpointCall {
	c.outcome, c.body = outcome, body
	return c
}

func (c endpointCall) badRequest(err error) endpointCall {
	c.failure = err.Error()
	return c.with(listenerwire.DispatchOutcomeBadRequest, listenerwire.DispatchBadRequest{
		RequestID: c.requestID, Outcome: listenerwire.DispatchOutcomeBadRequest, Error: c.failure,
	})
}

// unavailable is a bad request where the request holds no id: an unavailable answer names one.
func (c endpointCall) unavailable(reason string, err error) endpointCall {
	if c.requestID == "" {
		return c.badRequest(errUnreadableRequestID)
	}
	c.reason, c.failure = reason, err.Error()
	return c.with(listenerwire.DispatchOutcomeUnavailable, listenerwire.DispatchUnavailable{
		RequestID: c.requestID, Outcome: listenerwire.DispatchOutcomeUnavailable,
		Reason: reason, Error: c.failure, RetryAfterMs: listenerwire.DispatchRetryAfterMs,
	})
}
