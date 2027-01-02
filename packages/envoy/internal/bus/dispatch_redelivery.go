package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
)

const (
	DispatchRedeliverySubject     = "dispatch.webhook-redelivery.v1"
	DispatchRedeliveryQueue       = "dispatch-webhook-redelivery"
	DispatchRedeliveryReplyPrefix = "_INBOX_envoy._webhook_redelivery."
)

const dispatchRedeliveryTimeout = 3 * time.Second

// DispatchRedeliveryRequestBytes bounds the JSON of one DispatchRedeliveryRequest: Dispatch answers
// a larger one with a refusal and does not decode it.
const DispatchRedeliveryRequestBytes = 8 << 10

type RedeliveryOperation string

const (
	RedeliveryAdmit   RedeliveryOperation = "admit"
	RedeliveryHold    RedeliveryOperation = "hold"
	RedeliveryAttempt RedeliveryOperation = "attempt"
	// RedeliveryCalls reports GitHub calls a listener's sweep sent, for Dispatch's GitHub rate counter.
	RedeliveryCalls RedeliveryOperation = "calls"
)

// DispatchRedeliveryRequest is a sweep's request to Dispatch. For a hold, Until is when the App's
// GitHub limit ends on the sweep's clock, which names the limit, and Stated is the end GitHub
// stated for it on GitHub's own clock (githubapp.RateLimitError.Stated): Dispatch holds the App
// until Stated plus a second (redeliver.AppHoldEnd) on the database's clock, so no clock of the
// sweep's enters the hold. Where GitHub stated no end (no Date, and a wait in seconds), Wait is how
// long the limit has left on the sweep's clock when the sweep sent it, and Dispatch holds the App
// for Wait from when it records it, once: Recorded is the end a Dispatch process recorded for the
// limit before, on the database's clock, which Dispatch then holds the App until, so no later
// record moves the end. Dispatch refuses a hold with no Until. Start is when the sweep
// met the limit, on the sweep's clock as Until is; zero from an earlier build. Dispatch reports a
// hold that has run out as the limit from Start to Until, as main's Dispatch reported the limit it
// met at the refusal.
// For an attempt, Failed is whether the sweep's read of GitHub failed, Kind is the
// githubreads.Kind of that failure and Cause its words, which Dispatch logs and does not store (githubreads.Failure.Public).
// For calls, Calls are GitHub calls the sweep sent, which Dispatch counts on its GitHub rate counter
// as main's Dispatch counted the calls of the sweep it ran, and Batch names the request: a sweep
// sends a request Dispatch did not answer again under its Batch, and Dispatch counts a Batch it
// counted already as nothing.
type DispatchRedeliveryRequest struct {
	Operation RedeliveryOperation  `json:"operation"`
	Hook      string               `json:"hook"`
	Until     time.Time            `json:"until,omitempty"`
	Start     time.Time            `json:"start,omitzero"`
	Wait      time.Duration        `json:"wait,omitempty"`
	Stated    time.Time            `json:"stated,omitzero"`
	Recorded  time.Time            `json:"recorded,omitzero"`
	Primary   bool                 `json:"primary,omitempty"`
	Failed    bool                 `json:"failed,omitempty"`
	Kind      string               `json:"kind,omitempty"`
	Cause     string               `json:"cause,omitempty"`
	Batch     string               `json:"batch,omitempty"`
	Calls     []RedeliveryCall     `json:"calls,omitempty"`
	Holds     []RedeliveryCallHold `json:"holds,omitempty"`
}

// RedeliveryCall is one request a sweep's App client sent: to GitHub with the App's JWT, or, where
// OtherOrigin or NoAppBearer says so, with no App bearer. It carries its method, its route
// (githubapp.RequestAnswer.PathTemplate), the status it was answered with, zero where no answer
// came, and the rate headers of that answer, each left out where none came.
type RedeliveryCall struct {
	Method    string `json:"method"`
	Path      string `json:"path"`
	Status    int    `json:"status,omitempty"`
	Resource  string `json:"resource,omitempty"`
	Limit     *int64 `json:"limit,omitempty"`
	Remaining *int64 `json:"remaining,omitempty"`
	Used      *int64 `json:"used,omitempty"`
	Reset     *int64 `json:"reset,omitempty"`
	// TookMicros is how long GitHub took to answer, in microseconds, for the counter's duration.
	TookMicros int64 `json:"took_us,omitempty"`
	// Unanswered is how a request GitHub did not answer ended, as githubrate's native receipts
	// name it (githubrate.UnansweredOutcome): timeout, canceled or transport. An empty one with
	// no Status, from a sweep that does not send it, is a transport failure.
	Unanswered string `json:"unanswered,omitempty"`
	// Refused is a call the sweep's client refused under a held limit and never sent; Resource is
	// the limit's resource, and no other field is set.
	Refused bool `json:"refused,omitempty"`
	// OtherOrigin is a trip to an origin other than GitHub's API, a redirect's target
	// (githubapp.RequestAnswer.OtherOrigin), which the client sends no bearer; the call names no
	// URL of it. NoAppBearer is a trip that carried no App bearer to GitHub's API in the App's
	// scope (githubapp.RequestAnswer.AppBearer false), a trip to another origin among them.
	// Dispatch counts a call with either set with no App credential, as main's counter counted
	// such a trip: no App JWT charge, and a native receipt of credential none. Both are left out
	// for a trip of the App's and for a refused call. Set, OtherOrigin adds 20 bytes to a call's
	// JSON and NoAppBearer 21, which the sweep counts against bus.DispatchRedeliveryRequestBytes
	// as it fills a request (redeliver's sweepCalls).
	OtherOrigin bool `json:"other_origin,omitempty"`
	NoAppBearer bool `json:"no_app_bearer,omitempty"`
}

// RedeliveryCallHold is a hold of the sweep's own, its backoff or its floor under the App's budget,
// which Dispatch reports on its GitHub rate counter as a hold on the caller's calls alone, as the
// App client's ReportCallerHold reported it while main's Dispatch ran the sweep.
type RedeliveryCallHold struct {
	StartedAt time.Time `json:"started_at"`
	Until     time.Time `json:"until"`
	Cause     string    `json:"cause"`
	Struck    int       `json:"struck,omitempty"`
}

// DispatchRedeliveryAnswer is Dispatch's answer to a DispatchRedeliveryRequest. For an admit, Held is
// Dispatch's decision that a GitHub limit it keeps holds the hook's App calls, Wait is how long that
// limit has left on Dispatch's database clock when it answered, and Until is when it ends on that
// clock, for logs. A sweep that reads Held waits Wait on its own clock, so the two clocks need not agree.
// For a hold with no Stated end, Recorded is the end Dispatch recorded for it on the database's
// clock, which a sweep that leaves the limit owed keeps for every later record of it.
type DispatchRedeliveryAnswer struct {
	OK       bool          `json:"ok"`
	Held     bool          `json:"held,omitempty"`
	Wait     time.Duration `json:"wait,omitempty"`
	Until    time.Time     `json:"until,omitempty"`
	Recorded time.Time     `json:"recorded,omitzero"`
}

// RequestDispatchRedelivery asks Dispatch on a reply subject that is private to the cluster.
func (c *Client) RequestDispatchRedelivery(ctx context.Context, request DispatchRedeliveryRequest) (DispatchRedeliveryAnswer, error) {
	ctx, cancel := context.WithTimeout(ctx, dispatchRedeliveryTimeout)
	defer cancel()
	data, err := json.Marshal(request)
	if err != nil {
		return DispatchRedeliveryAnswer{}, err
	}
	msg, err := askOnOwnReply(ctx, c, repliesUnder(DispatchRedeliveryReplyPrefix), &nats.Msg{Subject: DispatchRedeliverySubject, Data: data})
	if err != nil {
		return DispatchRedeliveryAnswer{}, fmt.Errorf("ask Dispatch about webhook redelivery: %w", err)
	}
	var answer DispatchRedeliveryAnswer
	if err := json.Unmarshal(msg.Data, &answer); err != nil {
		return DispatchRedeliveryAnswer{}, fmt.Errorf("decode Dispatch's webhook redelivery answer: %w", err)
	}
	if !answer.OK {
		return DispatchRedeliveryAnswer{}, errors.New("Dispatch refused the webhook redelivery request")
	}
	return answer, nil
}

// ServeDispatchRedelivery uses the client's recoverable core subscription until stopped.
func ServeDispatchRedelivery(ctx context.Context, client *Client, handle func(context.Context, DispatchRedeliveryRequest) (DispatchRedeliveryAnswer, error)) (func(), error) {
	service, cancel := context.WithCancel(ctx)
	var running sync.WaitGroup
	var mu sync.Mutex
	slots := make(chan struct{}, 4)
	respond := func(msg *nats.Msg, answer DispatchRedeliveryAnswer) {
		if data, err := json.Marshal(answer); err == nil {
			_ = msg.Respond(data)
		}
	}
	sub, err := client.SubscribeCore(DispatchRedeliverySubject, func(msg *nats.Msg) {
		suffix, private := strings.CutPrefix(msg.Reply, DispatchRedeliveryReplyPrefix)
		if msg.Subject != DispatchRedeliverySubject || !private || suffix == "" || strings.Contains(suffix, ".") {
			return
		}
		var request DispatchRedeliveryRequest
		if len(msg.Data) > DispatchRedeliveryRequestBytes || json.Unmarshal(msg.Data, &request) != nil {
			respond(msg, DispatchRedeliveryAnswer{})
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if service.Err() != nil {
			return
		}
		select {
		case slots <- struct{}{}:
			running.Go(func() {
				defer func() { <-slots }()
				call, done := context.WithTimeout(service, dispatchRedeliveryTimeout)
				defer done()
				answer, err := handle(call, request)
				if err != nil {
					slog.Warn("dispatch: webhook redelivery request failed", "operation", request.Operation, "error", err)
				}
				answer.OK = err == nil
				respond(msg, answer)
			})
		default:
			respond(msg, DispatchRedeliveryAnswer{})
		}
	}, DispatchRedeliveryQueue)
	if err != nil {
		cancel()
		client.releaseFailed(coreSubscription, DispatchRedeliverySubject)
		return nil, err
	}
	return sync.OnceFunc(func() {
		mu.Lock()
		cancel()
		mu.Unlock()
		// Main #20599 removed Client.UnsubscribeCore; this is its body: the registration is retired so
		// that no recovery binds it again, and the subscription it holds is unsubscribed at once.
		if active, _ := client.retire(sub); active != nil {
			_ = active.Unsubscribe()
		}
		running.Wait()
	}), nil
}
