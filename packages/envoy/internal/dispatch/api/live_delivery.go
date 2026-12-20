package api

import (
	"context"
	"time"
)

// liveDeliveredFrame is a fresh frame of one event, as an events subscription's live loop sends
// it (sendLiveEvent): the frame the page reads, and the event, with its created_at, whose delivery
// the socket observes once its write returns (liveSocket.writeFrame, events.DeliveredSocket). A
// frame of a replay or a catch-up after an overflow is sent as the bare LiveEventFrame, which the
// socket observes nothing of: it is no fresh delivery of its event.
type liveDeliveredFrame struct {
	frame   LiveEventFrame
	event   int64
	created time.Time
}

// sendLive queues frame, a fresh frame of event created at created, on the socket's stream
// (SendWait), marked for the socket's delivery series.
func (stream *liveSubscriptionStream) sendLive(ctx context.Context, frame LiveEventFrame, event int64, created time.Time) error {
	return stream.SendWait(ctx, liveDeliveredFrame{frame: frame, event: event, created: created})
}

// liveDeliverer is the stream of a socket that observes fresh frames; a stream a test stands in
// for the socket with is none, and is sent the bare frame.
type liveDeliverer interface {
	sendLive(ctx context.Context, frame LiveEventFrame, event int64, created time.Time) error
}

// sendLiveEvent sends sub's frame of event, which the relay published live, through stream: a
// fresh delivery of it, which a socket times from the event's commit.
func sendLiveEvent(ctx context.Context, stream liveStreamer, sub string, event relayedEvent) error {
	frame := liveEventFrame(sub, event)
	if deliverer, ok := stream.(liveDeliverer); ok {
		return deliverer.sendLive(ctx, frame, event.Event.ID, event.Event.CreatedAt)
	}
	return stream.SendWait(ctx, frame)
}
