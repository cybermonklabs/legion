package bus

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
)

// ControllerDeliveryServicePrefix names the private request subjects for Dispatch delivery permits.
const ControllerDeliveryServicePrefix = "envoy.dispatch.controller-delivery."

// ControllerDeliveryReplyPrefix is the service's only publishable reply family.
const ControllerDeliveryReplyPrefix = "envoy.dispatch.controller-delivery-reply."

// ControllerProjectionOperatorPrefix names the cutover operator's requests to one Dispatch worker.
// Only the ControllerCutoverOperator grant publishes here; no listener does.
const ControllerProjectionOperatorPrefix = "envoy.dispatch.controller-projection."

// ControllerProjectionReplyPrefix is the only reply family of ControllerProjectionOperatorPrefix.
const ControllerProjectionReplyPrefix = "envoy.dispatch.controller-projection-reply."

// ControllerDeliveryGateEnvVar enables the coordinated controller claim and delivery cutover.
const ControllerDeliveryGateEnvVar = "DISPATCH_CONTROLLER_DELIVERY_GATE"

const ControllerDeliveryServiceQueue = "dispatch-controller-delivery"

// HistoricalMailFloorSubject is the one request subject of the question about a mailbox's floor: Dispatch
// asks a listener for a session's floor on it, with the session in the body, and Dispatch alone publishes it.
const HistoricalMailFloorSubject = "envoy.dispatch.historical-mail-floor.v1"

// HistoricalMailFloorQueue is the queue group of the listeners that answer HistoricalMailFloorSubject.
const HistoricalMailFloorQueue = "envoy-historical-mail-floor"

// HistoricalMailFloorReplyPrefix begins the inbox of an answer about a mailbox's floor: the prefix and one
// token. Dispatch alone subscribes to it, and the listeners publish on it.
const HistoricalMailFloorReplyPrefix = "envoy.dispatch.historical-mail-floor-reply."

// WorkerOutboxReleaseOperationPrefix addresses the exact worker by its process ID.
const WorkerOutboxReleaseOperationPrefix = "release-outbox-"

// EdgeControllerClaimPrefix is addressed by the edge's granted project and machine.
const EdgeControllerClaimPrefix = "envoy.dispatch.edge-controller-claim."

// EdgeControllerClaimReplyPrefix carries the result to that edge machine alone.
const EdgeControllerClaimReplyPrefix = "envoy.dispatch.edge-controller-claim-reply."

const EdgeControllerClaimQueue = "dispatch-edge-controller-claim"

// EdgeControllerStateProject is reserved for reads of sessions admitted by the named edge.
const EdgeControllerStateProject = "state"

// ControllerDeliveryAnswer carries a decision or an error from the reservation authority.
type ControllerDeliveryAnswer struct {
	Value json.RawMessage `json:"value,omitempty"`
	Code  string          `json:"code,omitempty"`
	Error string          `json:"error,omitempty"`
}

// CallControllerDelivery sends a request to the Dispatch reservation authority. The authority's
// members share one queue, and a member that stopped without leaving it still takes its share of
// requests. So a request for an operation whose repeat answers as the first did is sent again on
// the same reply inbox after 1, 3 and 7 seconds while no member answers, and the first answer ends
// it. Every other operation is sent once. Either way the request keeps the one bound.
func (c *Client) CallControllerDelivery(ctx context.Context, operation string, input any) (ControllerDeliveryAnswer, error) {
	if !ConcreteSubject(operation) || strings.Contains(operation, ".") {
		return ControllerDeliveryAnswer{}, fmt.Errorf("invalid controller delivery operation %q", operation)
	}
	return c.requestControllerDelivery(ctx, ControllerDeliveryServicePrefix+operation, ControllerDeliveryReplyPrefix, input, controllerDeliveryResend(operation))
}

// RequestControllerDeliveryRPC sends a controller operation on one watched connection.
func (c *Client) RequestControllerDeliveryRPC(ctx context.Context, subject, replyPrefix string, input any) (ControllerDeliveryAnswer, error) {
	return c.requestControllerDelivery(ctx, subject, replyPrefix, input, 0)
}

func (c *Client) requestControllerDelivery(ctx context.Context, subject, replyPrefix string, input any, again time.Duration) (ControllerDeliveryAnswer, error) {
	data, err := json.Marshal(input)
	if err != nil {
		return ControllerDeliveryAnswer{}, err
	}
	if _, bounded := ctx.Deadline(); !bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.confirmedWait())
		defer cancel()
	}
	watch, err := c.watchForSend(ctx)
	if err != nil {
		return ControllerDeliveryAnswer{}, err
	}
	return c.requestControllerDeliveryOn(ctx, watch, subject, replyPrefix, data, again)
}

func (c *Client) requestControllerDeliveryOn(ctx context.Context, watch connWatch, subject, replyPrefix string, data []byte, again time.Duration) (ControllerDeliveryAnswer, error) {
	reply, err := c.requestConfirmedOnReply(ctx, watch, &nats.Msg{Subject: subject, Data: data}, false, again, replyPrefix+rand.Text())
	if err != nil {
		return ControllerDeliveryAnswer{}, fmt.Errorf("controller delivery %s: %w", subject, err)
	}
	var answer ControllerDeliveryAnswer
	if err := json.Unmarshal(reply.Data, &answer); err != nil {
		return ControllerDeliveryAnswer{}, fmt.Errorf("decode controller delivery %s: %w", subject, err)
	}
	if len(answer.Value) == 0 && answer.Error == "" {
		return ControllerDeliveryAnswer{}, fmt.Errorf("empty controller delivery answer for %s", subject)
	}
	return answer, nil
}

const controllerDeliveryFirstResend = time.Second

var controllerDeliveryRepeatable = map[string]bool{
	ControllerDeliveryStateOperation:                true,
	ControllerDeliveryPendingClaimsOperation:        true,
	ControllerHistoricalMailListOperation:           true,
	ControllerHistoricalMailTakenOperation:          true,
	ControllerDeliveryReserveOperation:              true,
	ControllerDeliveryFinishOperation:               true,
	ControllerDeliveryBatchReserveOperation:         true,
	ControllerDeliveryBatchFinishOperation:          true,
	ControllerDeliveryBeginClaimOperation:           false,
	ControllerDeliveryCompleteOperation:             false,
	ControllerDeliveryReturnArchitectOperation:      false,
	ControllerDeliveryAcceptArchitectOperation:      false,
	ControllerDeliveryArchitectDispositionOperation: false,
	ControllerHistoricalMailOperation:               false,
}

func controllerDeliveryResend(operation string) time.Duration {
	if strings.HasPrefix(operation, WorkerOutboxReleaseOperationPrefix) || !controllerDeliveryRepeatable[operation] {
		return 0
	}
	return controllerDeliveryFirstResend
}

// ServeControllerDelivery registers one member of the reservation authority's request queue.
func (c *Client) ServeControllerDelivery(ctx context.Context, handle func(context.Context, string, []byte) ControllerDeliveryAnswer) (*nats.Subscription, error) {
	return c.SubscribeCore(ControllerDeliveryServicePrefix+"*", controllerDeliveryResponder(ctx, c.log(), ControllerDeliveryServicePrefix, ControllerDeliveryReplyPrefix, handle), ControllerDeliveryServiceQueue)
}

// SubscribeControllerDeliveryOperation registers one exact operation on a dedicated core connection.
func SubscribeControllerDeliveryOperation(ctx context.Context, conn *nats.Conn, operation string, handle func(context.Context, string, []byte) ControllerDeliveryAnswer) (*nats.Subscription, error) {
	if !ConcreteSubject(operation) || strings.Contains(operation, ".") {
		return nil, fmt.Errorf("invalid controller delivery operation %q", operation)
	}
	return conn.QueueSubscribe(ControllerDeliveryServicePrefix+operation, ControllerDeliveryServiceQueue,
		controllerDeliveryResponder(ctx, slog.Default(), ControllerDeliveryServicePrefix, ControllerDeliveryReplyPrefix, handle))
}

// SubscribeControllerProjectionOperation registers one exact cutover operator operation on a
// dedicated core connection. It answers only a reply subject under ControllerProjectionReplyPrefix.
func SubscribeControllerProjectionOperation(ctx context.Context, conn *nats.Conn, operation string, handle func(context.Context, string, []byte) ControllerDeliveryAnswer) (*nats.Subscription, error) {
	if !ConcreteSubject(operation) || strings.Contains(operation, ".") {
		return nil, fmt.Errorf("invalid controller projection operation %q", operation)
	}
	return conn.Subscribe(ControllerProjectionOperatorPrefix+operation,
		controllerDeliveryResponder(ctx, slog.Default(), ControllerProjectionOperatorPrefix, ControllerProjectionReplyPrefix, handle))
}

func controllerDeliveryResponder(ctx context.Context, logger *slog.Logger, servicePrefix, replyPrefix string, handle func(context.Context, string, []byte) ControllerDeliveryAnswer) nats.MsgHandler {
	return func(message *nats.Msg) {
		if ctx.Err() != nil || !ControllerDeliveryReplyMatches(message.Reply, replyPrefix) {
			return
		}
		operation, found := strings.CutPrefix(message.Subject, servicePrefix)
		if !found || !ConcreteSubject(operation) || strings.Contains(operation, ".") {
			return
		}
		request, cancel := context.WithTimeout(ctx, PublishBound)
		defer cancel()
		answer := handle(request, operation, message.Data)
		encoded, err := json.Marshal(answer)
		if err != nil {
			logger.Error("encode the controller delivery reply", "operation", operation, "error", err)
			return
		}
		if err := message.Respond(encoded); err != nil {
			logger.Warn("send the controller delivery reply", "operation", operation, "error", err)
		}
	}
}

// ControllerDeliveryReplyMatches restricts an incoming reply target to one concrete inbox.
func ControllerDeliveryReplyMatches(subject, prefix string) bool {
	token, ok := strings.CutPrefix(subject, prefix)
	return ok && ConcreteSubject(token) && !strings.Contains(token, ".")
}
