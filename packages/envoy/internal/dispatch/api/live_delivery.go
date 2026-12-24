package api

import (
	"context"
	"time"
)

type liveDeliveredFrame struct {
	frame   LiveEventFrame
	event   int64
	created time.Time
}

func (stream *liveSubscriptionStream) sendLive(ctx context.Context, frame LiveEventFrame, event int64, created time.Time) error {
	return stream.SendWait(ctx, liveDeliveredFrame{frame: frame, event: event, created: created})
}

type liveDeliverer interface {
	sendLive(ctx context.Context, frame LiveEventFrame, event int64, created time.Time) error
}

func sendLiveEvent(ctx context.Context, stream liveStreamer, frame LiveEventFrame) error {
	if deliverer, ok := stream.(liveDeliverer); ok {
		return deliverer.sendLive(ctx, frame, frame.position, frame.createdAt)
	}
	return stream.SendWait(ctx, frame)
}
