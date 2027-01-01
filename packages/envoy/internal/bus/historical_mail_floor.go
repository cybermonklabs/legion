package bus

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"

	"github.com/nats-io/nats.go"
)

// ErrHistoricalMailFloorUnanswered says that no listener answered the floor request inside its bound.
var ErrHistoricalMailFloorUnanswered = errors.New("no listener answered the historical mailbox floor request")

// ErrHistoricalMailFloorRefused says that a listener answered the floor request with an error.
var ErrHistoricalMailFloorRefused = errors.New("the listener refused the historical mailbox floor request")

// ErrHistoricalMailOriginalPending says that the mailbox floor selects the original and its ack floor
// has not reached it, so the original can still reach the session.
var ErrHistoricalMailOriginalPending = errors.New("the mailbox floor shows the original still pending; repeat after the listener settles it")

// ErrHistoricalMailFloorSnapshotRefused says that the floor came from the floor-only process's
// snapshot, which proves a held copy settled but never an inventory-only copy pending.
var ErrHistoricalMailFloorSnapshotRefused = errors.New("only the floor-only process's snapshot answered the mailbox floor, and an inventory-only copy is not delivered on its answer")

// HistoricalMailFloorSnapshotResponder is the Responder of every floor that the floor-only process
// answers from the snapshot it took at its start.
const HistoricalMailFloorSnapshotResponder = "floor-only-snapshot"

// HistoricalMailFloorRequest names one session mailbox and the notification stream position at
// which Dispatch read the stream.
type HistoricalMailFloorRequest struct {
	StreamID  string `json:"stream_id"`
	SessionID string `json:"session_id"`
	Last      uint64 `json:"last_sequence"`
}

func (r HistoricalMailFloorRequest) check() error {
	if _, ok := SessionConsumerName(r.SessionID); !ok || r.StreamID == "" || len(r.StreamID) > 128 || r.Last == 0 || r.Last > math.MaxInt64 {
		return fmt.Errorf("invalid historical mailbox floor request for session %q", r.SessionID)
	}
	return nil
}

// RequestHistoricalMailboxFloor asks the listeners' queue for the floor of one session mailbox.
// The listener reads the session consumer selection before and after the floor and answers only
// when both agree, so the caller needs no right on the session consumers or their selection bucket.
// The request is sent again on the same inbox after 1, 2, 4 seconds while no member answers, within
// the caller's bound, or the client's confirmed wait when ctx has none.
func (c *Client) RequestHistoricalMailboxFloor(ctx context.Context, req HistoricalMailFloorRequest) (HistoricalMailboxFloor, error) {
	if err := req.check(); err != nil {
		return HistoricalMailboxFloor{}, err
	}
	data, err := json.Marshal(req)
	if err != nil {
		return HistoricalMailboxFloor{}, err
	}
	if _, bounded := ctx.Deadline(); !bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.confirmedWait())
		defer cancel()
	}
	watch, err := c.watchForSend(ctx)
	if err != nil {
		return HistoricalMailboxFloor{}, fmt.Errorf("%w: %w", ErrHistoricalMailFloorUnanswered, err)
	}
	reply, err := c.requestConfirmedOnReply(ctx, watch, &nats.Msg{Subject: HistoricalMailFloorSubject, Data: data}, false,
		controllerDeliveryFirstResend, HistoricalMailFloorReplyPrefix+rand.Text())
	if err != nil {
		return HistoricalMailboxFloor{}, fmt.Errorf("%w: %w", ErrHistoricalMailFloorUnanswered, err)
	}
	var answer ControllerDeliveryAnswer
	if err := json.Unmarshal(reply.Data, &answer); err != nil || (answer.Error == "") == (len(answer.Value) == 0) {
		return HistoricalMailboxFloor{}, fmt.Errorf("%w: the answer holds neither one floor nor one error", ErrHistoricalMailFloorRefused)
	}
	if answer.Error != "" {
		return HistoricalMailboxFloor{}, fmt.Errorf("%w: %s", ErrHistoricalMailFloorRefused, answer.Error)
	}
	var floor HistoricalMailboxFloor
	if err := json.Unmarshal(answer.Value, &floor); err != nil {
		return HistoricalMailboxFloor{}, fmt.Errorf("%w: decode the floor: %w", ErrHistoricalMailFloorRefused, err)
	}
	return floor, nil
}

// ServeHistoricalMailFloor registers this client as one member of the listeners' floor queue.
func (c *Client) ServeHistoricalMailFloor(ctx context.Context) (*nats.Subscription, error) {
	return c.serveHistoricalMailFloor(ctx, c.readSelectedHistoricalMailboxFloor)
}

// ServeHistoricalMailFloorSnapshot registers this client as one member of the listeners' floor
// queue that answers from snapshot, a floor read once per mailbox, and marks each floor with
// HistoricalMailFloorSnapshotResponder.
func (c *Client) ServeHistoricalMailFloorSnapshot(ctx context.Context, snapshot func(HistoricalMailFloorRequest) (HistoricalMailboxFloor, error)) (*nats.Subscription, error) {
	return c.serveHistoricalMailFloor(ctx, func(_ context.Context, req HistoricalMailFloorRequest) (HistoricalMailboxFloor, error) {
		if err := req.check(); err != nil {
			return HistoricalMailboxFloor{}, err
		}
		floor, err := snapshot(req)
		floor.Responder = HistoricalMailFloorSnapshotResponder
		return floor, err
	})
}

func (c *Client) serveHistoricalMailFloor(ctx context.Context, read func(context.Context, HistoricalMailFloorRequest) (HistoricalMailboxFloor, error)) (*nats.Subscription, error) {
	logger := c.log()
	return c.SubscribeCore(HistoricalMailFloorSubject, func(message *nats.Msg) {
		if ctx.Err() != nil || message.Subject != HistoricalMailFloorSubject || !ControllerDeliveryReplyMatches(message.Reply, HistoricalMailFloorReplyPrefix) {
			return
		}
		request, cancel := context.WithTimeout(ctx, PublishBound/2)
		defer cancel()
		encoded, err := json.Marshal(answerHistoricalMailFloor(request, message.Data, read))
		if err != nil {
			logger.Error("encode the historical mailbox floor reply", "error", err)
			return
		}
		if err := message.Respond(encoded); err != nil {
			logger.Warn("send the historical mailbox floor reply", "error", err)
		}
	}, HistoricalMailFloorQueue)
}

func answerHistoricalMailFloor(ctx context.Context, data []byte, read func(context.Context, HistoricalMailFloorRequest) (HistoricalMailboxFloor, error)) ControllerDeliveryAnswer {
	var req HistoricalMailFloorRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return ControllerDeliveryAnswer{Error: "decode the historical mailbox floor request: " + err.Error()}
	}
	floor, err := read(ctx, req)
	if err != nil {
		return ControllerDeliveryAnswer{Error: err.Error()}
	}
	value, err := json.Marshal(floor)
	if err != nil {
		return ControllerDeliveryAnswer{Error: "encode the historical mailbox floor: " + err.Error()}
	}
	return ControllerDeliveryAnswer{Value: value}
}

func (c *Client) readSelectedHistoricalMailboxFloor(ctx context.Context, req HistoricalMailFloorRequest) (HistoricalMailboxFloor, error) {
	if err := req.check(); err != nil {
		return HistoricalMailboxFloor{}, err
	}
	selection, fresh, err := c.historicalMailSelection(ctx, req.StreamID)
	if err != nil {
		return HistoricalMailboxFloor{}, err
	}
	floor, err := c.readHistoricalMailboxFloor(ctx, req.StreamID, req.SessionID, req.Last, fresh)
	if err != nil {
		return HistoricalMailboxFloor{}, err
	}
	after, afterFresh, err := c.historicalMailSelection(ctx, req.StreamID)
	if err != nil {
		return HistoricalMailboxFloor{}, err
	}
	if fresh != afterFresh || !reflect.DeepEqual(selection, after) {
		return HistoricalMailboxFloor{}, errors.New("the session consumer selection changed while reading the mailbox floor")
	}
	return floor, nil
}
