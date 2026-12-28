package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
)

type streamStep int

const (
	afterCreate streamStep = iota + 1
	afterRaise
	afterOpen
)

func (s streamStep) String() string {
	switch s {
	case afterCreate:
		return "create"
	case afterRaise:
		return "raise"
	case afterOpen:
		return "open"
	}
	return "streamStep(" + strconv.Itoa(int(s)) + ")"
}

func (s streamStep) awaitsApply() bool {
	return s == afterCreate
}

const startHangGuard = 36 * time.Second

var errHangGuard = errors.New("the start's hang guard passed")

func hangGuard(ctx context.Context, guard time.Duration) (context.Context, context.CancelFunc) {
	return waitClockOf(ctx).WithTimeoutCause(ctx, guard, fmt.Errorf("%w after %s: %w", errHangGuard, guard, context.DeadlineExceeded))
}

type waitClockKey struct{}

func withWaitClock(ctx context.Context, c clock.Clock) context.Context {
	return context.WithValue(ctx, waitClockKey{}, c)
}

func waitClockOf(ctx context.Context) clock.Clock {
	if c, ok := ctx.Value(waitClockKey{}).(clock.Clock); ok {
		return c
	}
	return clock.Real()
}

const bucketAppliedInterval = 25 * time.Millisecond

func pause(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-timer.C:
		return nil
	}
}

func leaderless(info *nats.StreamInfo) bool {
	return info.Config.Replicas > 1 && leaderNotServing(info) != ""
}

func leaderNotServing(info *nats.StreamInfo) string {
	switch {
	case info.Cluster == nil || info.Cluster.Leader == "":
		return "the stream has no leader yet"
	case info.Config.Replicas > 1 && info.Cluster.LeaderSince == nil:
		return info.Cluster.Leader + " leads the stream and takes no write yet"
	}
	return ""
}

func awaitStreamLeader(ctx context.Context, logger *slog.Logger, js nats.JetStreamContext, step streamStep, stream string) error {
	return awaitStream(ctx, logger, js, step, stream, "the stream had no leader that takes writes", "envoy nats stream has no leader yet, waiting", leaderNotServing)
}

func awaitStream(ctx context.Context, logger *slog.Logger, js nats.JetStreamContext, step streamStep, stream, want, waiting string, short func(*nats.StreamInfo) string) error {
	behind := "no read of the stream answered yet"
	unread := true
	ended := func(inFlight bool, cause error) error {
		switch {
		case unread && inFlight:
			return fmt.Errorf("%s %s: the wait ended, a read in flight: %s: %w", step, stream, behind, cause)
		case unread:
			return fmt.Errorf("%s %s: the wait ended: %s: %w", step, stream, behind, cause)
		case inFlight:
			return fmt.Errorf("%s %s: the last read that answered: %s: %s; the next read did not answer before the wait ended: %w", step, stream, want, behind, cause)
		}
		return fmt.Errorf("%s %s: %s when the wait ended: %s: %w", step, stream, want, behind, cause)
	}
	limits := readLimitOf(ctx)
	for attempt := 1; ; attempt++ {
		info, wait, answered, err := limitedRead(ctx, limits, func() (*nats.StreamInfo, error) { return js.StreamInfo(stream) })
		switch {
		case !answered && ctx.Err() != nil:
			return ended(true, context.Cause(ctx))
		case !answered:
			behind, unread = fmt.Sprintf("the stream's read drew no answer within %s", wait), true
		case refusedBeforeSending(err):
			behind, unread = "the stream's read was refused before it was sent: "+err.Error(), true
		case unanswered(err) || errors.Is(err, ErrReconnecting):
			behind, unread = "the stream's read drew no answer: "+err.Error(), true
		case step.awaitsApply() && BucketMissing(err):
			behind, unread = "the member has not applied the create yet: "+err.Error(), false
		case err != nil:
			return fmt.Errorf("%s %s: read the stream: %w", step, stream, err)
		default:
			behind, unread = short(info), false
		}
		if behind == "" {
			return nil
		}
		if attempt == 1 {
			message := waiting
			if unread {
				message = "envoy nats stream not read yet, waiting"
			}
			logger.Warn(message,
				slog.String("stream", stream),
				slog.String("behind", behind),
				slog.String("retry_in", bucketAppliedInterval.String()))
		}
		awaitStreamReconnect(ctx, limits.clock, js, err)
		if paused := pause(ctx, bucketAppliedInterval); paused != nil {
			return ended(false, paused)
		}
	}
}

type jetStreamConn interface {
	connection() *nats.Conn
}

func streamConn(js nats.JetStreamContext) *nats.Conn {
	for {
		switch wrapped := js.(type) {
		case refusalReads:
			js = wrapped.JetStreamContext
		case contextRequests:
			js = wrapped.JetStreamContext
		case jetStreamConn:
			return wrapped.connection()
		default:
			return nil
		}
	}
}

func awaitStreamReconnect(ctx context.Context, clk clock.Clock, js nats.JetStreamContext, err error) {
	if errors.Is(err, ErrRequestLostWithConnection) {
		awaitReconnect(ctx, clk, err)
		return
	}
	if !errors.Is(err, ErrReconnecting) {
		return
	}
	if conn := streamConn(js); conn != nil {
		waitCtx, cancel := clk.WithTimeout(ctx, RequestTimeout)
		defer cancel()
		_ = awaitConnected(waitCtx, conn)
	}
}

func awaitApplied[T any](ctx context.Context, logger *slog.Logger, what, waiting string, named slog.Attr, missing func(error) bool, read func() (T, error)) (T, error) {
	var lastMiss error
	for attempt := 1; ; attempt++ {
		value, err := read()
		drewNoAnswer := unanswered(err) || errors.Is(err, ErrReconnecting) || errors.Is(err, context.Canceled)
		if drewNoAnswer && lastMiss != nil && ctx.Err() != nil {
			return value, fmt.Errorf("%w; the next read did not answer before the wait ended: %w", lastMiss, err)
		}
		if err == nil || !missing(err) {
			return value, err
		}
		lastMiss = err
		if attempt == 1 {
			logger.Warn(waiting, named,
				slog.String("error", err.Error()),
				slog.String("retry_in", bucketAppliedInterval.String()))
		}
		if ended := pause(ctx, bucketAppliedInterval); ended != nil {
			return value, fmt.Errorf("%w; the member had not applied %s when the wait ended: %w", err, what, ended)
		}
	}
}

func sentAgain[T any](ctx context.Context, logger *slog.Logger, request string, send func() (T, error)) (T, error) {
	var last T
	var lastErr, refusal error
	for sends := 1; ; sends++ {
		answer, answered, err := Bounded(ctx, nil, send)
		if !answered {
			return last, unansweredUntil(sends, lastErr, refusal, context.Cause(ctx))
		}
		if LockHeld(ctx) && (errors.Is(err, ErrRequestLostWithConnection) || errors.Is(err, ErrReconnecting)) {
			return answer, err
		}
		switch {
		case refusedBeforeSending(err):
			sends--
			refusal = err
			logger.Warn(refusedWhileReconnectingWarning, slog.String("request", request), slog.Int("sent", sends))
		case !unanswered(err):
			return answer, err
		default:
			last, lastErr = answer, err
			logger.Warn("envoy nats stream request unanswered; sending it again",
				slog.String("request", request), slog.Int("sent", sends), slog.String("error", err.Error()))
		}
		awaitReconnect(ctx, readLimitOf(ctx).clock, err)
		if ended := pause(ctx, bucketAppliedInterval); ended != nil {
			return last, unansweredUntil(sends, lastErr, refusal, ended)
		}
	}
}

const refusedWhileReconnectingWarning = "envoy nats stream request refused while NATS reconnects; sending it again once connected"

func awaitReconnect(ctx context.Context, clk clock.Clock, err error) {
	var refused reconnectingSend
	lost := errors.Is(err, ErrRequestLostWithConnection)
	if !lost && (!errors.As(err, &refused) || refused.conn == nil) {
		return
	}
	waitCtx, cancel := clk.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	if lost {
		Reconnected(waitCtx, err)
		return
	}
	_ = awaitConnected(waitCtx, refused.conn)
}

func unansweredUntil(sends int, last, refusal, ended error) error {
	switch {
	case last != nil:
		return fmt.Errorf("%d sends drew no answer when the wait ended: %w: %w", sends, last, ended)
	case refusal != nil && sends > 0:
		return fmt.Errorf("%d sends drew no answer when the wait ended, after a send refused before it left: %w: %w", sends, refusal, ended)
	case refusal != nil:
		return fmt.Errorf("nothing was sent when the wait ended, the last send refused before it left: %w: %w", refusal, ended)
	}
	return fmt.Errorf("no send answered when the wait ended: %w", ended)
}

const firstReadLimit = 630 * time.Millisecond

type firstReadLimitKey struct{}

func firstReadLimitOf(ctx context.Context) time.Duration {
	if first, ok := ctx.Value(firstReadLimitKey{}).(time.Duration); ok {
		return first
	}
	return firstReadLimit
}

type readLimit struct {
	first, limit time.Duration
	clock        clock.Clock
}

type readLimitKey struct{}

func withReadLimit(ctx context.Context) context.Context {
	first := firstReadLimitOf(ctx)
	return context.WithValue(ctx, readLimitKey{}, &readLimit{first: first, limit: first, clock: waitClockOf(ctx)})
}

func readLimitOf(ctx context.Context) *readLimit {
	if run, ok := ctx.Value(readLimitKey{}).(*readLimit); ok {
		return run
	}
	first := firstReadLimitOf(ctx)
	return &readLimit{first: first, limit: first, clock: clock.Real()}
}

func (r *readLimit) lost() {
	r.limit = min(2*r.limit, RequestTimeout)
}

func (r *readLimit) answered(took time.Duration) {
	r.limit = min(max(r.first, 3*took), RequestTimeout)
}

func limitedRead[T any](ctx context.Context, limit *readLimit, read func() (T, error)) (value T, wait time.Duration, answered bool, err error) {
	wait = limit.limit
	readCtx, cancel := limit.clock.WithTimeout(ctx, wait)
	defer cancel()
	sent := limit.clock.Now()
	value, answered, err = Bounded(readCtx, nil, read)
	switch {
	case answered && (errors.Is(err, ErrRequestLostWithConnection) || refusedBeforeSending(err)):
	case !answered || unanswered(err):
		limit.lost()
	case errors.Is(err, ErrReconnecting):
	default:
		limit.answered(limit.clock.Now().Sub(sent))
	}
	return value, wait, answered, err
}

func readAgain[T any](ctx context.Context, logger *slog.Logger, request string, limit *readLimit, read func() (T, error)) (T, error) {
	return sentAgain(ctx, logger, request, func() (T, error) {
		value, wait, answered, err := limitedRead(ctx, limit, read)
		if !answered {
			err = fmt.Errorf("no answer within %s: %w", wait, context.DeadlineExceeded)
		}
		return value, err
	})
}
