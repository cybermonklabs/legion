package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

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

const noLeaderInterval = 250 * time.Millisecond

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
	_, err := awaitLedStream(ctx, logger, js, step, stream)
	return err
}

func awaitLedStream(ctx context.Context, logger *slog.Logger, js nats.JetStreamContext, step streamStep, stream string) (led *nats.StreamInfo, err error) {
	err = awaitStream(ctx, logger, js, step, stream, "the stream had no leader that takes writes", "envoy nats stream has no leader yet, waiting", func(info *nats.StreamInfo) string {
		led = info
		return leaderNotServing(info)
	})
	return led, err
}

func awaitStream(ctx context.Context, logger *slog.Logger, js nats.JetStreamContext, step streamStep, stream, want, waiting string, short func(*nats.StreamInfo) string) error {
	behind := "no read of the stream answered yet"
	var leaderless noLeaderAnswer
	limits := readLimitOf(ctx)
	for attempt := 1; ; attempt++ {
		info, wait, answered, err := limitedRead(ctx, limits, func() (*nats.StreamInfo, error) { return js.StreamInfo(stream) })
		switch {
		case !answered && ctx.Err() != nil:
			return leaderless.named(fmt.Errorf("%s %s: %s when the wait ended, a read in flight: %s: %w", step, stream, want, behind, context.Cause(ctx)))
		case !answered:
			behind = fmt.Sprintf("the stream's read drew no answer within %s", wait)
		case unanswered(err) || errors.Is(err, ErrReconnecting):
			behind = "the stream's read drew no answer: " + err.Error()
		case step.awaitsApply() && BucketMissing(err):
			behind = "the member has not applied the create yet: " + err.Error()
		case leaderless.drew(logger, stream+" STREAM.INFO", err):
			behind = "JetStream has no leader yet"
		case err != nil:
			return fmt.Errorf("%s %s: read the stream: %w", step, stream, err)
		default:
			behind = short(info)
		}
		if behind == "" {
			return nil
		}
		if attempt == 1 {
			logger.Warn(waiting,
				slog.String("stream", stream),
				slog.String("behind", behind),
				slog.String("retry_in", againAfter(err).String()))
		}
		awaitStreamReconnect(ctx, limits.clock, js, err)
		if ended := pause(ctx, againAfter(err)); ended != nil {
			return leaderless.named(fmt.Errorf("%s %s: %s when the wait ended: %s: %w", step, stream, want, behind, ended))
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
		if err != nil && !missing(err) && lastMiss != nil && ctx.Err() != nil {
			return value, fmt.Errorf("%w; the member had not applied %s when the wait ended: %w", lastMiss, what, err)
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
	return sentAgainWhile(ctx, logger, request, func(err error) bool { return NoLeader(err) || unanswered(err) }, send)
}

// AgainWhileNoLeader sends a request again each time a member answers it that JetStream has no
// leader (NoLeader), 250 ms after that answer, until another answer comes, which it returns, or
// ctx ends. The request must be one that may be done twice. A send that draws no answer is not
// repeated. The error at ctx's end names the last such answer. The first one is logged at WARN
// under request, by the logger of the client that owns conn.
func AgainWhileNoLeader[T any](ctx context.Context, conn *nats.Conn, request string, send func() (T, error)) (T, error) {
	return sentAgainWhile(ctx, loggerOwning(conn), request, NoLeader, send)
}

func sentAgainWhile[T any](ctx context.Context, logger *slog.Logger, request string, again func(error) bool, send func() (T, error)) (T, error) {
	var last T
	var lastErr error
	var leaderless noLeaderAnswer
	unansweredSends := 0
	for {
		answer, answered, err := Bounded(ctx, nil, send)
		if !answered {
			return last, leaderless.until(unansweredSends, lastErr, context.Cause(ctx))
		}
		if !again(err) {
			if unanswered(err) {
				err = leaderless.named(err)
			}
			return answer, err
		}
		if !leaderless.drew(logger, request, err) {
			unansweredSends++
			last, lastErr = answer, err
			logger.Warn("envoy nats stream request unanswered; sending it again",
				slog.String("request", request), slog.Int("sent", unansweredSends), slog.String("error", err.Error()))
			awaitReconnect(ctx, readLimitOf(ctx).clock, err)
		}
		if ended := pause(ctx, againAfter(err)); ended != nil {
			return last, leaderless.until(unansweredSends, lastErr, ended)
		}
	}
}

// NoLeader reports whether err is the answer "JetStream system temporarily unavailable" (error
// code 10008), which a member of a cluster gives while it knows no JetStream leader. Each member
// answers by its own view, so the leader may have done the request all the same: a caller sends
// again only what may be done twice.
func NoLeader(err error) bool {
	var legacy nats.JetStreamError
	if errors.As(err, &legacy) && legacy.APIError() != nil && legacy.APIError().ErrorCode == nats.JSErrCodeJetStreamNotAvailable {
		return true
	}
	var modern jetstream.JetStreamError
	return errors.As(err, &modern) && modern.APIError() != nil && modern.APIError().ErrorCode == jetstream.ErrorCode(nats.JSErrCodeJetStreamNotAvailable)
}

func againAfter(err error) time.Duration {
	if NoLeader(err) {
		return noLeaderInterval
	}
	return bucketAppliedInterval
}

type noLeaderAnswer struct{ err error }

func (a *noLeaderAnswer) drew(logger *slog.Logger, request string, err error) bool {
	if !NoLeader(err) {
		return false
	}
	if a.err == nil {
		logger.Warn("envoy nats stream request answered that JetStream has no leader yet; sending it again",
			slog.String("request", request), slog.String("error", err.Error()),
			slog.String("retry_in", noLeaderInterval.String()))
	}
	a.err = err
	return true
}

func (a *noLeaderAnswer) named(ended error) error {
	if a.err == nil || NoLeader(ended) {
		return ended
	}
	return fmt.Errorf("%w; an earlier answer was that JetStream had no leader: %w", ended, a.err)
}

func (a *noLeaderAnswer) until(sends int, last, ended error) error {
	if sends == 0 && a.err != nil {
		return fmt.Errorf("every answer was that JetStream had no leader when the wait ended: %w: %w", a.err, ended)
	}
	return a.named(unansweredUntil(sends, last, ended))
}

func awaitReconnect(ctx context.Context, clk clock.Clock, err error) {
	if !errors.Is(err, ErrRequestLostWithConnection) {
		return
	}
	waitCtx, cancel := clk.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	Reconnected(waitCtx, err)
}

func unansweredUntil(sends int, last, ended error) error {
	if last == nil {
		return fmt.Errorf("no send answered when the wait ended: %w", ended)
	}
	return fmt.Errorf("%d sends drew no answer when the wait ended: %w: %w", sends, last, ended)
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
	case answered && (errors.Is(err, ErrRequestLostWithConnection) || errors.Is(err, ErrReconnecting)):
	case !answered || unanswered(err):
		limit.lost()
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
