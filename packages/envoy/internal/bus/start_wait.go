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
	"github.com/sjawhar/envoy/eventline"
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

func (c *Client) ownWaits(ctx context.Context) context.Context {
	return withNoLeaderReturned(withWaitClock(ctx, c.ownClock()), c)
}

type noLeaderReturnedKey struct{}

func withNoLeaderReturned(ctx context.Context, c *Client) context.Context {
	if c == nil || !c.noLeaderReadsReturned {
		return ctx
	}
	return context.WithValue(ctx, noLeaderReturnedKey{}, true)
}

func noLeaderReturned(ctx context.Context) bool {
	returned, _ := ctx.Value(noLeaderReturnedKey{}).(bool)
	return returned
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
	unread := true
	var leaderless noLeaderAnswer
	ended := func(inFlight bool, cause error) error {
		switch {
		case unread && inFlight:
			return leaderless.named(fmt.Errorf("%s %s: the wait ended, a read in flight: %s: %w", step, stream, behind, cause))
		case unread:
			return leaderless.named(fmt.Errorf("%s %s: the wait ended: %s: %w", step, stream, behind, cause))
		case inFlight:
			return leaderless.named(fmt.Errorf("%s %s: the last read that answered: %s: %s; the next read did not answer before the wait ended: %w", step, stream, want, behind, cause))
		}
		return leaderless.named(fmt.Errorf("%s %s: %s when the wait ended: %s: %w", step, stream, want, behind, cause))
	}
	limits := readLimitOf(ctx)
	for attempt := 1; ; attempt++ {
		info, wait, answered, err := limitedRead(ctx, limits, func() (*nats.StreamInfo, error) { return js.StreamInfo(stream) })
		eventline.APIError("awaitStream", "STREAM.INFO", err)
		switch {
		case !answered && ctx.Err() != nil:
			return ended(true, context.Cause(ctx))
		case !answered:
			behind, unread = fmt.Sprintf("the stream's read drew no answer within %s", wait), true
		case refusedUnsent(err):
			behind, unread = "the stream's read was refused before it was sent: "+err.Error(), true
		case unanswered(err) || errors.Is(err, ErrReconnecting):
			behind, unread = "the stream's read drew no answer: "+err.Error(), true
		case step.awaitsApply() && BucketMissing(err):
			behind, unread = "the member has not applied the create yet: "+err.Error(), false
		case leaderless.drew(logger, stream+" STREAM.INFO", err):
			behind, unread = "JetStream has no leader yet", true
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
				slog.String("retry_in", againAfter(err).String()))
		}
		awaitReconnect(ctx, limits.clock, streamConn(js), err)
		if paused := pause(ctx, againAfter(err)); paused != nil {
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
			js = wrapped.servedJetStream
		case contextRequests:
			js = wrapped.servedJetStream
		case jetStreamConn:
			return wrapped.connection()
		default:
			return nil
		}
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
	return sentAgainWhile(ctx, logger, request, func(err error) bool { return NoLeader(err) || unanswered(err) }, send)
}

func sentAgainWhile[T any](ctx context.Context, logger *slog.Logger, request string, again func(error) bool, send func() (T, error)) (T, error) {
	var last T
	var lastErr, refusal error
	var leaderless noLeaderAnswer
	unansweredSends := 0
	for sends := 1; ; sends++ {
		answer, answered, err := Bounded(ctx, nil, send)
		if !answered {
			return last, leaderless.until(unansweredSends, lastErr, refusal, context.Cause(ctx))
		}
		if refusedUnsent(err) {
			if LockHeld(ctx) {
				return answer, err
			}
			sends--
			refusal = err
			logger.Warn(refusedWhileReconnectingWarning, slog.String("request", request), slog.Int("sent", sends))
			awaitReconnect(ctx, readLimitOf(ctx).clock, nil, err)
			if ended := pause(ctx, bucketAppliedInterval); ended != nil {
				return last, leaderless.until(unansweredSends, lastErr, refusal, ended)
			}
			continue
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
			awaitReconnect(ctx, readLimitOf(ctx).clock, nil, err)
		}
		if ended := pause(ctx, againAfter(err)); ended != nil {
			return last, leaderless.until(unansweredSends, lastErr, refusal, ended)
		}
	}
}

const refusedWhileReconnectingWarning = "envoy nats stream request refused while NATS reconnects; sending it again once connected"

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

func (a *noLeaderAnswer) until(sends int, last, refusal, ended error) error {
	if sends == 0 && a.err != nil {
		return fmt.Errorf("every answer was that JetStream had no leader when the wait ended: %w: %w", a.err, ended)
	}
	return a.named(unansweredUntil(sends, last, refusal, ended))
}

func awaitReconnect(ctx context.Context, clk clock.Clock, conn *nats.Conn, err error) {
	lost := errors.Is(err, ErrRequestLostWithConnection)
	var refused reconnectingSend
	if errors.As(err, &refused) && refused.conn != nil {
		conn = refused.conn
	}
	if !lost && (conn == nil || !errors.Is(err, ErrReconnecting)) {
		return
	}
	waitCtx, cancel := clk.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	if lost {
		Reconnected(waitCtx, err)
		return
	}
	_ = awaitConnected(waitCtx, conn)
}

func refusedUnsent(err error) bool {
	var refused reconnectingSend
	return errors.As(err, &refused) && (refusedWhileReconnecting(refused.refusal) || errors.Is(refused.refusal, ErrNoServerVersion))
}

func unansweredUntil(sends int, last, refusal, ended error) error {
	switch {
	case last != nil:
		return fmt.Errorf("%d sends drew no answer when the wait ended: %w: %w", sends, last, ended)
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

type durableWaitKey struct{}

func durableLimitOf(ctx context.Context) *readLimit {
	run := readLimitOf(ctx)
	wait, ok := ctx.Value(durableWaitKey{}).(time.Duration)
	if !ok {
		return run
	}
	return &readLimit{first: wait, limit: wait, clock: run.clock}
}

func withTwoSendsBefore(ctx context.Context, end time.Time) context.Context {
	run := *readLimitOf(ctx)
	run.limit = min(run.limit, end.Sub(run.clock.Now())/2)
	return context.WithValue(ctx, readLimitKey{}, &run)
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
	case answered && (errors.Is(err, ErrRequestLostWithConnection) || refusedUnsent(err)):
	case !answered || unanswered(err):
		limit.lost()
	case errors.Is(err, ErrReconnecting):
	default:
		limit.answered(limit.clock.Now().Sub(sent))
	}
	return value, wait, answered, err
}

func readAgain[T any](ctx context.Context, logger *slog.Logger, request string, limit *readLimit, read func() (T, error)) (T, error) {
	return readAgainEach(ctx, logger, request, limit, nil, read)
}

func sendUnwrapped[T any](send func() (T, error)) (T, error) {
	return send()
}

func readAgainEach[T any](ctx context.Context, logger *slog.Logger, request string, limit *readLimit, each func(send func() (T, error)) (T, error), read func() (T, error)) (T, error) {
	var none T
	var lastErr, refusal error
	var leaderless noLeaderAnswer
	unansweredSends := 0
	answers, over := make(chan sentRead[T]), make(chan struct{})
	defer close(over)
	open := 0
	answeredWithin := func(ctx context.Context, newest int) (sentRead[T], bool) {
		got, answered := firstUsableAnswer(ctx, logger, answers, newest, &open)
		if answered && !unanswered(got.err) && !refusedInReconnect(got.err) {
			limit.answered(limit.clock.Now().Sub(got.sent))
		}
		return got, answered
	}
	readAgainOnNoLeader := func(got sentRead[T]) bool {
		if !NoLeader(got.err) || noLeaderReturned(ctx) {
			return false
		}
		return leaderless.drew(logger, request, got.err)
	}
	for sends := 1; ; sends++ {
		if ctx.Err() != nil {
			return none, leaderless.until(unansweredSends, lastErr, refusal, context.Cause(ctx))
		}
		wait := limit.limit
		waiting, stop := limit.clock.WithTimeout(ctx, wait)
		open++
		sendRead(waiting, answers, over, logger, sends, limit.clock.Now(), each, read)
		got, answered := answeredWithin(waiting, sends)
		stop()
		again := bucketAppliedInterval
		switch {
		case answered && refusedUnsent(got.err) && LockHeld(ctx):
			return got.value, got.err
		case answered && refusedUnsent(got.err):
			sends--
			refusal = got.err
			logger.Warn(refusedWhileReconnectingWarning, slog.String("request", request), slog.Int("sent", sends))
			reconnecting, stop := context.WithCancel(ctx)
			refused := got.err
			go func() {
				defer stop()
				awaitReconnect(reconnecting, limit.clock, nil, refused)
			}()
			earlier, answered := answeredWithin(reconnecting, 0)
			stop()
			if answered && !readAgainOnNoLeader(earlier) {
				return earlier.value, earlier.err
			}
		case answered && readAgainOnNoLeader(got):
			again = noLeaderInterval
		case answered && !unanswered(got.err):
			return got.value, got.err
		case !answered && ctx.Err() != nil:
			return none, leaderless.until(unansweredSends, lastErr, refusal, context.Cause(ctx))
		default:
			if !answered {
				got.err = fmt.Errorf("no answer within %s: %w", wait, context.DeadlineExceeded)
			}
			if !errors.Is(got.err, ErrRequestLostWithConnection) {
				limit.lost()
			}
			unansweredSends++
			lastErr = got.err
			logger.Warn("envoy nats stream request unanswered; sending it again",
				slog.String("request", request), slog.Int("sent", sends), slog.String("error", lastErr.Error()))
			awaitReconnect(ctx, limit.clock, nil, lastErr)
		}
		pausing, stop := context.WithTimeout(ctx, again)
		got, answered = answeredWithin(pausing, 0)
		stop()
		if answered && !readAgainOnNoLeader(got) {
			return got.value, got.err
		}
	}
}

type sentRead[T any] struct {
	boundedAnswer[T]
	send int
	sent time.Time
}

func sendRead[T any](waiting context.Context, answers chan<- sentRead[T], over <-chan struct{}, logger *slog.Logger, send int, sent time.Time, each func(send func() (T, error)) (T, error), read func() (T, error)) {
	log := func() *slog.Logger { return logger }
	var run *boundedRun[T]
	if each == nil {
		run = startBounded(read)
	}
	go func() {
		var got boundedAnswer[T]
		if each != nil {
			// Release the bucket probe at this attempt's limit even when the read can still answer later.
			value, err := each(func() (T, error) {
				var none T
				if waiting.Err() != nil {
					return none, context.Cause(waiting)
				}
				run = startBounded(read)
				select {
				case got = <-run.answers:
					run = nil
					return got.value, got.err
				case <-waiting.Done():
					return none, context.Cause(waiting)
				}
			})
			if run == nil {
				got.value, got.err = value, err
			}
		}
		if run != nil {
			select {
			case got = <-run.answers:
			case <-over:
				_ = run.leave(log, nil)
				return
			}
		}
		select {
		case answers <- sentRead[T]{boundedAnswer: got, send: send, sent: sent}:
		case <-over:
			got.raise(log)
		}
	}()
}

func refusedInReconnect(err error) bool {
	var named reconnectingSend
	if errors.As(err, &named) {
		return refusedUnsent(err)
	}
	return errors.Is(Reconnecting(err), ErrReconnecting)
}

func firstUsableAnswer[T any](ctx context.Context, logger *slog.Logger, answers <-chan sentRead[T], newest int, open *int) (sentRead[T], bool) {
	for {
		var got sentRead[T]
		select {
		case got = <-answers:
		case <-ctx.Done():
			select {
			case got = <-answers:
			default:
				return sentRead[T]{}, false
			}
		}
		*open--
		got.raise(func() *slog.Logger { return logger })
		silent, refused := unanswered(got.err), refusedInReconnect(got.err)
		switch {
		case !silent && !refused, got.send == newest && (silent || refusedUnsent(got.err) || *open == 0):
			return got, true
		case newest > 0 && *open == 0:
			got.err = fmt.Errorf("no send is open any more: %w: %w", context.DeadlineExceeded, got.err)
			return got, true
		}
	}
}

func readNotificationStream(ctx context.Context, logger *slog.Logger, js nats.JetStreamContext) (*nats.StreamInfo, error) {
	return readAgain(ctx, logger, Stream+" STREAM.INFO", readLimitOf(ctx), func() (*nats.StreamInfo, error) { return js.StreamInfo(Stream) })
}

func readDurable(ctx context.Context, logger *slog.Logger, js nats.JetStreamContext, name string) (*nats.ConsumerInfo, error) {
	return readAgain(ctx, logger, name+" CONSUMER.INFO", durableLimitOf(ctx), func() (*nats.ConsumerInfo, error) {
		return js.ConsumerInfo(Stream, name, nats.Context(ctx))
	})
}

func awaitDurableLeader(ctx context.Context, logger *slog.Logger, js nats.JetStreamContext, info *nats.ConsumerInfo) error {
	for attempt := 1; info.Cluster != nil && info.Cluster.Leader == ""; attempt++ {
		if attempt == 1 {
			logger.Warn("envoy nats durable has no leader yet, waiting",
				slog.String("stream", Stream), slog.String("durable", info.Name), slog.String("retry_in", bucketAppliedInterval.String()))
		}
		if ended := pause(ctx, bucketAppliedInterval); ended != nil {
			return fmt.Errorf("the durable %s had no leader when the wait ended: %w", info.Name, ended)
		}
		read, err := readDurable(ctx, logger, js, info.Name)
		if err != nil {
			return err
		}
		info = read
	}
	return nil
}
