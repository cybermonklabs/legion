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

type RedeliveryOperation string

const (
	RedeliveryAdmit   RedeliveryOperation = "admit"
	RedeliveryHold    RedeliveryOperation = "hold"
	RedeliveryAttempt RedeliveryOperation = "attempt"
)

// DispatchRedeliveryRequest is a sweep's request to Dispatch. For a hold, Until is when the App's
// GitHub limit ends on the sweep's clock, and Wait is how long that limit has left on the same clock
// when the sweep sent it. Dispatch holds the App for Wait on its own clock, so the two clocks need
// not agree; a hold with no Wait left holds nothing, and Dispatch refuses a hold with no Until. For an
// attempt, Failed is whether the sweep's read of GitHub failed, Kind is the githubreads.Kind of that
// failure and Cause its words, which Dispatch logs and does not store (githubreads.Failure.Public).
type DispatchRedeliveryRequest struct {
	Operation RedeliveryOperation `json:"operation"`
	Hook      string              `json:"hook"`
	Until     time.Time           `json:"until,omitempty"`
	Wait      time.Duration       `json:"wait,omitempty"`
	Primary   bool                `json:"primary,omitempty"`
	Failed    bool                `json:"failed,omitempty"`
	Kind      string              `json:"kind,omitempty"`
	Cause     string              `json:"cause,omitempty"`
}

// DispatchRedeliveryAnswer is Dispatch's answer to a DispatchRedeliveryRequest. For an admit, Held is
// Dispatch's decision that a GitHub limit it keeps holds the hook's App calls, Wait is how long that
// limit has left on Dispatch's database clock when it answered, and Until is when it ends on that
// clock, for logs. A sweep that reads Held waits Wait on its own clock, so the two clocks need not agree.
type DispatchRedeliveryAnswer struct {
	OK    bool          `json:"ok"`
	Held  bool          `json:"held,omitempty"`
	Wait  time.Duration `json:"wait,omitempty"`
	Until time.Time     `json:"until,omitempty"`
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
		if len(msg.Data) > 8<<10 || json.Unmarshal(msg.Data, &request) != nil {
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
		_ = client.UnsubscribeCore(sub)
		running.Wait()
	}), nil
}
