package core

import (
	"context"

	"errors"

	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/dispatchwire"
)

var errLiveSocketClosed = errors.New("dispatch: the live socket closed")

type LiveSubscription interface{ Stop() }

type LiveStreamer interface {
	SendWait(ctx context.Context, frame any) error
	Holds(scope string) bool
}

type NatsExitWait struct {
	Ctx                    context.Context    `json:"-" dispatch:"private"`
	Expire                 context.CancelFunc `json:"-" dispatch:"private"`
	AbandonedSubscriptions atomic.Int64       `json:"-" dispatch:"private"`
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
	Resumes bool                                                                                                                                            `json:"-" dispatch:"private"`
	Start   func(ctx context.Context, stream LiveStreamer, sub string, view LiveView, resume *EventsLiveResume) (LiveSubscription, *dispatchwire.LiveError) `json:"-" dispatch:"private"`
}

type LiveSub struct {
	Streamed *StreamedLiveSub `json:"-" dispatch:"private"`
}

type StreamedLiveSub struct {
	Running LiveSubscription        `json:"-" dispatch:"private"`
	Stream  *LiveSubscriptionStream `json:"-" dispatch:"private"`
}

type LiveSubscriptionStream struct {
	Socket  *LiveSocket `json:"-" dispatch:"private"`
	Stopped atomic.Bool `json:"-" dispatch:"private"`
	// Withdrawn keeps back the agent frames that still wait for the socket's writer.
	Withdrawn atomic.Bool `json:"-" dispatch:"private"`
	progress  EventWriteProgress
}

type LiveStreamFrame struct {
	from  *LiveSubscriptionStream
	frame any
}

type EventWriteProgress struct {
	Written int64             `json:"-" dispatch:"private"`
	Dropped []QueuedLiveEvent `json:"-" dispatch:"private"`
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
