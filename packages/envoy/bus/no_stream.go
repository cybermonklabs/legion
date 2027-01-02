package bus

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/natsconn"
)

func sentAgainWhileNoStream[T any](ctx context.Context, send func() (T, error), willNotTake func(context.Context) bool) (T, error) {
	for sent := 1; ; sent++ {
		value, err := send()
		if !isNoStreamResponse(err) || willNotTake(ctx) {
			return value, err
		}
		if nearEnd(ctx) || noStreamClockOf(ctx).Sleep(ctx, noStreamPause(sent, rand.Int64N)) != nil || nearEnd(ctx) {
			return value, err
		}
	}
}

type noStreamClockKey struct{}

func noStreamClockOf(ctx context.Context) clock.Clock {
	if c, ok := ctx.Value(noStreamClockKey{}).(clock.Clock); ok {
		return c
	}
	return clock.Real()
}

func isNoStreamResponse(err error) bool {
	return errors.Is(err, nats.ErrNoStreamResponse) || errors.Is(err, jetstream.ErrNoStreamResponse)
}

// NoStreamMargin is the time a key-value write keeps between the end of each send and its caller's
// deadline: its first send ends that long before the caller's deadline.
const NoStreamMargin = 100 * time.Millisecond

func nearEnd(ctx context.Context) bool {
	if ctx.Err() != nil {
		return true
	}
	deadline, ok := ctx.Deadline()
	return ok && time.Until(deadline) < NoStreamMargin
}

func noStreamPause(sent int, draw func(n int64) int64) time.Duration {
	return natsconn.PromptRedialWait(sent, draw)
}

func streamGone(ctx context.Context, owner *Client, read func() error, listed func(context.Context) (bool, error)) bool {
	limit := readLimitOf(ctx)
	_, _, answered, err := limitedRead(ctx, limit, func() (struct{}, error) { return struct{}{}, read() })
	if !answered || !streamNotFound(err) {
		return false
	}
	return !streamAssigned(ctx, limit, owner, listed)
}

func streamWillNotTake(ctx context.Context, subject string, owner *Client, read func() (*nats.StreamInfo, error), listed func(context.Context) (bool, error)) bool {
	limit := readLimitOf(ctx)
	info, _, answered, err := limitedRead(ctx, limit, read)
	if !answered {
		return false
	}
	if err != nil {
		if !streamNotFound(err) {
			return false
		}
		return !streamAssigned(ctx, limit, owner, listed)
	}
	return !subjectsCapture(info.Config.Subjects, subject)
}

func streamAssigned(ctx context.Context, limit *readLimit, owner *Client, listed func(context.Context) (bool, error)) bool {
	readCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	found, _, answered, err := limitedRead(ctx, limit, func() (bool, error) {
		return listed(readCtx)
	})
	if !answered {
		return false
	}
	if err != nil {
		if errors.Is(err, ErrPublishDenied) {
			owner.logStreamNamesRefusal(err)
		}
		return false
	}
	return found
}

func (c *Client) logStreamNamesRefusal(err error) {
	if c == nil || !c.streamNamesRefusalLogged.CompareAndSwap(false, true) {
		return
	}
	c.log().Warn("envoy nats STREAM.NAMES refused; write classified gone without meta leader assignment read",
		slog.String("name", c.name),
		slog.String("subject", jsAPI("STREAM.NAMES")),
		slog.String("error", err.Error()),
	)
}
