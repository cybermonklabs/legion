package core

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

var errLiveSocketClosed = errors.New("dispatch: the live socket closed")

type LiveSubscription interface{ Stop() }

type LiveStreamer interface {
	SendWait(ctx context.Context, frame any) error
	Holds(scope string) bool
}

type NatsExitWait struct {
	Ctx                   context.Context    `json:"-" dispatch:"private"`
	Expire                context.CancelFunc `json:"-" dispatch:"private"`
	DeferredSubscriptions atomic.Int64       `json:"-" dispatch:"private"`
	mu                    sync.Mutex
	timer                 *natsExitTimer
	timerWork             duty.Work
	waited                bool
}

type natsExitTimer struct {
	timer    *time.Timer
	deadline time.Time
	stopped  chan bool
}

func (timer *natsExitTimer) stop() {
	if timer.timer.Stop() {
		timer.stopped <- !time.Now().Before(timer.deadline)
	}
}

func (timer *natsExitTimer) run(expire context.CancelFunc) {
	select {
	case <-timer.timer.C:
	case due := <-timer.stopped:
		if !due {
			return
		}
	}
	expire()
}

func (exit *NatsExitWait) Arm(deadline time.Time) {
	if deadline.IsZero() {
		return
	}
	exit.mu.Lock()
	defer exit.mu.Unlock()
	if exit.waited {
		return
	}
	if exit.timer != nil {
		exit.timer.stop()
	}
	if left := time.Until(deadline); left > 0 {
		timer := &natsExitTimer{
			timer:    time.NewTimer(left),
			deadline: deadline,
			stopped:  make(chan bool, 1),
		}
		exit.timer = timer
		if !exit.timerWork.Go(func() { timer.run(exit.Expire) }) {
			timer.timer.Stop()
		}
		return
	}
	exit.Expire()
}

func (exit *NatsExitWait) Wait() {
	exit.mu.Lock()
	exit.waited = true
	exit.timerWork.Stop()
	if exit.timer != nil {
		exit.timer.stop()
	}
	exit.mu.Unlock()
	exit.timerWork.Wait()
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
	Socket    *LiveSocket `json:"-" dispatch:"private"`
	Stopped   atomic.Bool `json:"-" dispatch:"private"`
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
