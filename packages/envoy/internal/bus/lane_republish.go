package bus

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/laneaccept"
)

// The notification stream has one duplicate window for all its subjects, so a user that may publish
// any subject it stores, an agent subject among them, can plant the message id a later publish of a
// lane laneaccept covers will carry. A publish of such a lane settles each duplicate answer with
// republishPastPlants (settleLaneDuplicate): the copy the answer names is its own only where a
// reader of the lane takes it as the same event (foreignLaneCopy), and otherwise the envelope is
// published again under laneaccept.RepublishMsgID.

// LaneRepublishMetric counts the publishes of a lane laneaccept covers that the stream answered as
// a duplicate of a copy that is not the publisher's and that were therefore published again,
// labelled lane (dispatch, github or legion).
const LaneRepublishMetric = "envoy_notification_republished_total"

// NewLaneRepublishCounter registers LaneRepublishMetric on registry, for CountLaneRepublishes.
func NewLaneRepublishCounter(registry *metrics.Registry) *metrics.Counter {
	return registry.NewCounter(LaneRepublishMetric,
		"Publishes of Dispatch's, GitHub's or the Legion state lane sent again because the stream held another message under their id.")
}

// CountLaneRepublishes counts on counter each publish of a lane laneaccept covers that the client
// publishes again from now on. A process calls it once its metrics registry exists, which is after
// its client connects; a client it was never called on counts nothing.
func (c *Client) CountLaneRepublishes(counter *metrics.Counter) {
	c.laneRepublishes.Store(counter)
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

// storedNotificationAt reads the message the notification stream holds at sequence seq, whatever
// its subject. Its errors are NextStoredMessage's.
func (c *Client) storedNotificationAt(ctx context.Context, seq uint64) (StoredMessage, error) {
	return c.storedMessage(ctx, storedMessageAPI, struct {
		Seq uint64 `json:"seq"`
	}{Seq: seq})
}

// foreignLaneCopy says why stored, the copy the notification stream answered a publish of item
// under sentUnder as a duplicate of, is not the publisher's own, or answers "" where it is. Its own
// copy carries no header the server writes on a copy of a direct get or a republish, sentUnder as
// its Nats-Msg-Id and item's topic as its subject, is a copy a reader of the lane takes
// (laneaccept.Notification), and carries item's dedupe key. The payload is not compared: an event
// whose key names it is one event however its deliveries differ (GitHub sends one delivery to each
// installation of the App, with the same delivery id), and the stream keeps one copy of it by design.
func foreignLaneCopy(stored StoredMessage, item contracts.Envelope, sentUnder string) string {
	if name := stored.DirectGetHeader(); name != "" {
		return "it carries " + name + ", which the server sets on a copy of a direct get or a republish"
	}
	if stored.MsgID != sentUnder {
		return fmt.Sprintf("its Nats-Msg-Id is %q", stored.MsgID)
	}
	if stored.Subject != item.Topic {
		return "it is stored on " + stored.Subject
	}
	held, reason := laneaccept.Notification(stored.Subject, stored.Header, stored.Data)
	if reason != laneaccept.OK {
		return "a reader of the lane refuses it (" + string(reason) + ")"
	}
	if held.DedupeKey != item.DedupeKey {
		return fmt.Sprintf("it carries dedupe key %q", held.DedupeKey)
	}
	return ""
}

// settleLaneDuplicate takes ack, the notification stream's answer to a publish of item under msgID
// on a lane laneaccept covers, and settles a duplicate answer with republishPastPlants: send
// publishes item again under the id it is given. It returns the answer that stands, and the error of
// a read or a publish that failed, or ErrPlantedDuplicate. A publish it sent again is counted
// (CountLaneRepublishes).
func (c *Client) settleLaneDuplicate(ctx context.Context, item contracts.Envelope, msgID string, ack StoredAck,
	send func(id string) (StoredAck, error)) (StoredAck, error) {
	ack, republished, err := c.republishPastPlants(ctx, msgID, ack, c.storedNotificationAt,
		func(stored StoredMessage, sentUnder string) string { return foreignLaneCopy(stored, item, sentUnder) },
		laneaccept.RepublishMsgID, send)
	if republished {
		if counter := c.laneRepublishes.Load(); counter != nil {
			counter.Inc([2]string{"lane", laneOf(item.Topic)})
		}
	}
	return ack, err
}
