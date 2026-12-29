package core

import (
	"context"

	"errors"

	"sync/atomic"
	"time"
)

var errLiveSocketClosed = errors.New("dispatch: the live socket closed")

type LiveSubscription interface{ StopForAPI() }

type LiveStreamer interface {
	SendWait(ctx context.Context, frame any) error
	Holds(scope string) bool
}

type NatsExitWait struct {
	Ctx                    context.Context
	Expire                 context.CancelFunc
	AbandonedSubscriptions atomic.Int64
}

func (exit *NatsExitWait) Arm(deadline time.Time) {
	if deadline.IsZero() {
		return
	}
	if left := time.Until(deadline); left > 0 {
		time.AfterFunc(left, exit.Expire)
		return
	}
	exit.Expire()
}

type LiveKind struct {
	Resumes bool
	Start   func(ctx context.Context, stream LiveStreamer, sub string, view LiveView, resume *EventsLiveResume) (LiveSubscription, *LiveError)
}

type LiveSub struct {
	Streamed *StreamedLiveSub
}

type StreamedLiveSub struct {
	Running LiveSubscription
	Stream  *LiveSubscriptionStream
}

type LiveSubscriptionStream struct {
	Socket   *LiveSocket
	Stopped  atomic.Bool
	progress EventWriteProgress
}

type LiveStreamFrame struct {
	from  *LiveSubscriptionStream
	frame any
}

type EventWriteProgress struct {
	Written int64
	Dropped []QueuedLiveEvent
}

type EventCursorBarrier chan EventWriteProgress

func (stream *LiveSubscriptionStream) SendWait(ctx context.Context, frame any) error {
	if err := stream.ended(ctx); err != nil {
		return err
	}
	select {
	case stream.Socket.Stream <- LiveStreamFrame{from: stream, frame: frame}:
		return nil
	case <-ctx.Done():
	case <-stream.Socket.Closed:
	}
	return stream.ended(ctx)
}

func (stream *LiveSubscriptionStream) ended(ctx context.Context) error {
	select {
	case <-stream.Socket.Closed:
		return errLiveSocketClosed
	default:
		return ctx.Err()
	}
}

func (stream *LiveSubscriptionStream) Holds(scope string) bool { return stream.Socket.holds(scope) }
