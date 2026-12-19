package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/laneaccept"
)

// The notification stream has one duplicate window for all its subjects, so a user that may publish
// any subject the stream stores, an agent subject among them, can plant the message id a genuine
// publish of a lane laneaccept covers will carry, and the stream then answers that publish as a
// duplicate and drops it. So a publish of such a lane that the stream answers as a duplicate (and
// not as the duplicate of a resend of the same call, StoredAck.Resent) reads the copy the stream
// holds at the sequence the answer names, and takes the answer only when that copy is its own: a
// copy a reader of the lane takes (laneaccept.Notification) with this envelope's payload, an earlier
// attempt of the same event whose acknowledgement was lost. Otherwise it publishes the envelope
// again under the republish id of that copy's sequence (laneaccept.RepublishMsgID), which every
// reader takes and dedupes by the envelope's key, and checks that publish's answer the same way, at
// most maxLaneRepublishes times.

// maxLaneRepublishes is how many republishes a publish makes before it fails with
// ErrPlantedDuplicate: a planter that also planted each republish id ahead of the publisher.
const maxLaneRepublishes = 3

// ErrPlantedDuplicate is the failure of a publish of a lane laneaccept covers whose every republish
// the stream also answered as a duplicate of a copy that is not the publisher's: nothing of the
// envelope is stored, so its caller fails it and it is sent again (GitHub's redelivery, Dispatch's
// outbox).
var ErrPlantedDuplicate = errors.New("the stream holds another message under each id the publish was sent under")

// LaneRepublishMetric counts the republishes of a lane laneaccept covers, labelled lane (dispatch,
// github or legion).
const LaneRepublishMetric = "envoy_notification_republished_total"

// NewLaneRepublishCounter registers LaneRepublishMetric on registry, for CountLaneRepublishes.
func NewLaneRepublishCounter(registry *metrics.Registry) *metrics.Counter {
	return registry.NewCounter(LaneRepublishMetric,
		"Publishes of Dispatch's, GitHub's or the Legion state lane sent again because the stream held another message under their id.")
}

// CountLaneRepublishes counts on counter each republish of a lane laneaccept covers that the
// client makes from now on. A process calls it once its metrics registry exists, which is after
// its client connects; a client it was never called on counts nothing.
func (c *Client) CountLaneRepublishes(counter *metrics.Counter) {
	c.laneRepublishes.Store(counter)
}

// StoredMessageAt reads the message the notification stream holds at sequence seq, whatever its
// subject, with STREAM.MSG.GET. Its errors are NextStoredMessage's.
func (c *Client) StoredMessageAt(ctx context.Context, seq uint64) (StoredMessage, error) {
	return c.storedMessage(ctx, struct {
		Seq uint64 `json:"seq"`
	}{Seq: seq})
}

// laneOf is the lane label of a subject laneaccept covers.
func laneOf(subject string) string {
	switch {
	case strings.HasPrefix(subject, DispatchTopicPrefix):
		return "dispatch"
	case strings.HasPrefix(subject, contracts.GithubTopicPrefix):
		return "github"
	default:
		return "legion"
	}
}

// ownCopy reports whether stored, the copy the stream answered a publish of item as a duplicate of,
// is the publisher's own: a copy a reader of the lane takes, carrying item's dedupe key and payload.
// A copy the stream no longer holds is none.
func ownCopy(stored StoredMessage, item contracts.Envelope) bool {
	held, reason := laneaccept.Notification(stored.Subject, stored.Header, stored.Data)
	return reason == laneaccept.OK && held.DedupeKey == item.DedupeKey && held.Payload == item.Payload
}

// republishPastPlants takes ack, the answer to a publish of item under msgID, and republishes item
// while the answer is a duplicate of a copy that is not its own (the comment above
// maxLaneRepublishes), with send as each republish's send and read as its read of a stored copy. It
// returns the answer of the publish that stored item or found its own copy, or ErrPlantedDuplicate.
func (c *Client) republishPastPlants(ctx context.Context, item contracts.Envelope, msgID string, ack StoredAck,
	send func(id string) (StoredAck, error)) (StoredAck, error) {
	for republished := 0; ack.Duplicate && !ack.Resent; republished++ {
		stored, err := c.StoredMessageAt(ctx, ack.Sequence)
		if err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
			return StoredAck{}, fmt.Errorf("bus: read the copy the stream holds under %s's message id at sequence %d: %w", item.Topic, ack.Sequence, err)
		}
		if err == nil && ownCopy(stored, item) {
			return ack, nil
		}
		if republished == maxLaneRepublishes {
			return StoredAck{}, fmt.Errorf("bus: %w: %s after %d republishes", ErrPlantedDuplicate, item.Topic, republished)
		}
		id := laneaccept.RepublishMsgID(msgID, ack.Sequence)
		c.log().Warn("bus: the stream answered a publish as a duplicate of a message that is not the publisher's, so it publishes the envelope again under a republish id",
			slog.String("topic", item.Topic), slog.String("msg_id", msgID), slog.Uint64("planted_sequence", ack.Sequence),
			slog.String("planted_subject", stored.Subject), slog.String("republish_id", id))
		if counter := c.laneRepublishes.Load(); counter != nil {
			counter.Inc([2]string{"lane", laneOf(item.Topic)})
		}
		if ack, err = send(id); err != nil {
			return StoredAck{}, err
		}
	}
	return ack, nil
}
