package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

// redeliveryCountedOrigin is the origin the replayed calls name; the counter reads only its path,
// to leave GitHub's free /rate_limit uncounted.
const redeliveryCountedOrigin = "https://api.github.com"

// redeliveryCallCounter counts on Dispatch's GitHub rate counter what the listener's webhook
// redelivery sweep reports it sent (bus.RedeliveryCalls), under the caller kind
// githubreads.WebhookRedelivery and the App's JWT, as main's Dispatch counted the sweep it ran on
// the same counter (main's webhookSweeper: githubapp.WithRateCounter and ReportCallerHold). It
// replays each call through the counter's transport (githubrate.Counter.Transport) over an answer
// made of the call's status and rate headers, which sends nothing: so the counter records the call,
// its duration, the App JWT count, the per-caller totals and the native receipt as it recorded the
// call the sweep sent on main; a call GitHub did not answer fails as the listener's request ended,
// a timeout, a cancellation or a transport failure (bus.RedeliveryCall.Unanswered), so the receipt
// names the outcome main's receipt named. A call the sweep's client refused under a held limit is
// counted as refused (githubrate.Counter.Refused), and a hold of the sweep's own is reported as a
// hold on the caller's calls alone (githubapp.Client.ReportCallerHold). A request whose batch it
// counted already (bus.DispatchRedeliveryRequest.Batch), one the sweep sent again after an answer
// that did not reach it, counts nothing.
type redeliveryCallCounter struct {
	counter *githubrate.Counter
	// app is the App's name on the counter, as githubapp.New names it: its ID where configured,
	// else its client ID.
	app string
	// token stands for the App's JWT, registered as the App's credential so that the receipts
	// name the credential as the sweep's JWT named it.
	token string

	mu sync.Mutex
	// counted holds the batches counted, at most redeliveryBatchesKept, the oldest first in order.
	counted map[string]bool
	order   []string
}

// redeliveryBatchesKept bounds the batches the counter remembers having counted: a sweep sends a
// request again at its next batch or sweep, long before this many later requests.
const redeliveryBatchesKept = 1024

func newRedeliveryCallCounter(counter *githubrate.Counter, app *auth.AppConfig) *redeliveryCallCounter {
	if counter == nil || app == nil {
		return nil
	}
	name := app.ClientID
	if app.ID > 0 {
		name = strconv.FormatInt(app.ID, 10)
	}
	return &redeliveryCallCounter{counter: counter, app: name, token: rand.Text(), counted: map[string]bool{}}
}

// firstCount reports whether batch is not one the counter counted, and remembers it; an empty batch,
// from a sweep that names none, is always counted.
func (c *redeliveryCallCounter) firstCount(batch string) bool {
	if batch == "" {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.counted[batch] {
		return false
	}
	if len(c.order) >= redeliveryBatchesKept {
		delete(c.counted, c.order[0])
		c.order = c.order[1:]
	}
	c.counted[batch] = true
	c.order = append(c.order, batch)
	return true
}

type redeliveryCallKey struct{}

var (
	errRedeliveryCallUnanswered = errors.New("the listener's request got no answer from GitHub")
	errRedeliveryCallTimedOut   = fmt.Errorf("the listener's request to GitHub timed out: %w", context.DeadlineExceeded)
	errRedeliveryCallCanceled   = fmt.Errorf("the listener stopped its request to GitHub: %w", context.Canceled)
)

// redeliveryAnswers answers a replayed call with the status and rate headers GitHub gave the
// listener, and a call GitHub did not answer with an error of the outcome the listener's request
// had (githubrate.UnansweredOutcome reads it back).
type redeliveryAnswers struct{}

func (redeliveryAnswers) RoundTrip(request *http.Request) (*http.Response, error) {
	call, _ := request.Context().Value(redeliveryCallKey{}).(bus.RedeliveryCall)
	if call.Status == 0 {
		switch call.Unanswered {
		case "timeout":
			return nil, errRedeliveryCallTimedOut
		case "canceled":
			return nil, errRedeliveryCallCanceled
		}
		return nil, errRedeliveryCallUnanswered
	}
	header := http.Header{}
	if call.Resource != "" {
		header.Set("X-RateLimit-Resource", call.Resource)
	}
	for _, field := range []struct {
		name  string
		value *int64
	}{
		{"X-RateLimit-Limit", call.Limit}, {"X-RateLimit-Remaining", call.Remaining},
		{"X-RateLimit-Used", call.Used}, {"X-RateLimit-Reset", call.Reset},
	} {
		if field.value != nil {
			header.Set(field.name, strconv.FormatInt(*field.value, 10))
		}
	}
	return &http.Response{StatusCode: call.Status, Status: strconv.Itoa(call.Status) + " " + http.StatusText(call.Status),
		Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1, Header: header, Body: http.NoBody, Request: request}, nil
}

// count counts request's holds and calls, once for each batch; nil counts nothing. It sends no
// request anywhere.
func (c *redeliveryCallCounter) count(ctx context.Context, hook string, request bus.DispatchRedeliveryRequest) error {
	if c == nil || !c.firstCount(request.Batch) {
		return nil
	}
	ctx = githubrate.WithApp(githubrate.WithCaller(context.WithoutCancel(ctx), string(githubreads.WebhookRedelivery)), c.app)
	if holds := c.counter.Accumulator(); holds != nil {
		held := limitstate.Held{Key: githubrate.AppKey(c.app), Kind: githubrate.ScopeApp, ID: c.app,
			Stops: githubrate.StopsCaller, StopsName: string(githubreads.WebhookRedelivery)}
		for _, hold := range request.Holds {
			if hold.Until.IsZero() || hold.StartedAt.IsZero() {
				continue
			}
			limit := limitstate.Limit{Scope: ratelimit.RedeliveryScope(hook), StartedAt: hold.StartedAt, Until: hold.Until,
				Cause: githubrate.Cause(hold.Cause)}
			holds.AddHold(held.Key, limitstate.HoldOf(limit, held, hold.Struck))
		}
	}
	if len(request.Calls) == 0 {
		return nil
	}
	authorization := "Bearer " + c.token
	c.counter.RegisterApp(c.token)
	transport := c.counter.Transport(redeliveryCountedOrigin, redeliveryAnswers{})
	for _, call := range request.Calls {
		if call.Refused {
			c.counter.Refused(ctx, authorization, call.Resource)
			continue
		}
		callCtx := context.WithValue(ctx, redeliveryCallKey{}, call)
		if call.TookMicros > 0 {
			callCtx = githubrate.WithDuration(callCtx, time.Duration(call.TookMicros)*time.Microsecond)
		}
		replayed, err := http.NewRequestWithContext(callCtx, call.Method, redeliveryCountedOrigin+call.Path, http.NoBody)
		if err != nil {
			continue
		}
		replayed.Header.Set("Authorization", authorization)
		if response, err := transport.RoundTrip(replayed); err == nil {
			_ = response.Body.Close()
		}
	}
	return nil
}
