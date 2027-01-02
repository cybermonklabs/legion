package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/publish"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const laneNotStoredAlert = "lane-not-stored"

func (r *outbox) publishLane(ctx context.Context, row record.OutboxRow, id string, message notify.LaneMessage) error {
	message.DedupeKey, message.Nonce = record.OutboxPublishKey(row.ID, row.CreatedAt), row.PublishNonce
	message.ID = message.DedupeKey + id
	if r.laneStream != nil {
		err := r.laneStream.Store(ctx, message)
		var refused *publish.Refused
		if !errors.As(err, &refused) {
			return err
		}
		switch refused.Reason {
		case publish.ReasonOutsideGrant:
			r.alertLane(message.Topic, refused, "The daemon sends the lane by the listener's publish route until its NATS login may publish to it.")
		case publish.ReasonTooLarge:
			r.alertLane(message.Topic, refused, "The daemon drops the message, and the lane goes on with the next one.")
			return fmt.Errorf("publish to %s: %w", message.Topic, notify.ErrMessageRefused{Status: http.StatusRequestEntityTooLarge, Message: refused.Error()})
		default:
			r.alertLane(message.Topic, refused, "The message stays queued, and the daemon sends it again until the stream takes it.")
			return err
		}
	}
	if r.notices == nil {
		return fmt.Errorf("outbox row %d has no publisher for %s", row.ID, message.Topic)
	}
	_, err := r.notices.Publish(ctx, message.Topic, message.Message, message.Payload, message.DedupeKey)
	return err
}

func (r *outbox) alertLane(topic string, refused *publish.Refused, next string) {
	key := laneNotStoredAlert + "/" + topic + "/" + string(refused.Reason)
	if _, told := r.lanesTold.LoadOrStore(key, struct{}{}); told {
		return
	}
	alert := alertline.Alert{Project: r.dispatchProject, Kind: laneNotStoredAlert, Issue: r.dispatchProject, Key: key,
		Text: fmt.Sprintf("Envoy's stream did not store the daemon's message to %s (%s): %v. %s", topic, refused.Reason, refused.Err, next)}
	go retryUntilApplied(r.life, r.logger(), alertRetryFirst, alertRetryMost, "raise the alert of a lane that the stream did not store",
		func(ctx context.Context) error {
			if err := r.alerts.Deliver(ctx, alert); !errors.Is(err, alertline.ErrNoTopic) {
				return err
			}
			return nil
		})
}
