package bus

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
)

var ErrReconnecting = errors.New("NATS is reconnecting")

type reconnectingSend struct {
	refusal error
	conn    *nats.Conn
	seen    string
}

func (e reconnectingSend) Error() string {
	if e.seen == "" {
		return "bus: " + ErrReconnecting.Error()
	}
	return "bus: " + e.seen
}

func (e reconnectingSend) Unwrap() []error { return []error{ErrReconnecting, e.refusal} }

func Reconnecting(err error) error {
	return reconnectingOn(nil, err)
}

func reconnectingOn(conn *nats.Conn, err error) error {
	if err == nil {
		return nil
	}
	var named reconnectingSend
	if errors.As(err, &named) {
		return err
	}
	if refusedWhileReconnecting(err) {
		return reconnectingSend{refusal: err, conn: conn}
	}
	return err
}

func refusedWhileReconnecting(err error) bool {
	return errors.Is(err, nats.ErrReconnectBufExceeded) || errors.Is(err, nats.ErrConnectionReconnecting)
}

func serverAnsweredRequest(err error) bool {
	return apiAnswered(err) || errors.Is(err, ErrPublishDenied)
}

func serverAnswered(err error) bool {
	return !unanswered(err) && apiAnswered(err)
}

func apiAnswered(err error) bool {
	var apiErr *nats.APIError
	return errors.As(err, &apiErr)
}

type maybeSent struct{ error }

func (e maybeSent) Unwrap() error { return e.error }

func mayHaveGoneOut(err error) bool {
	var sent maybeSent
	var flush flushFailed
	return errors.As(err, &sent) || errors.As(err, &flush) || errors.Is(err, ErrPublishUnconfirmed)
}

type namedRequests struct {
	nats.JetStreamContext
	conn             *nats.Conn
	bucketCreateWait time.Duration
	unwatched        bool
	opts             *[]nats.JSOpt
}

func (j namedRequests) connection() *nats.Conn { return j.conn }

func JetStreamOn(conn *nats.Conn, opts ...nats.JSOpt) (nats.JetStreamContext, error) {
	return jetStreamOn(conn, 0, opts...)
}

func jetStreamOn(conn *nats.Conn, bucketCreateWait time.Duration, opts ...nats.JSOpt) (servedJetStream, error) {
	opts = slices.Clone(opts)
	if bucketCreateWait != 0 {
		opts = append(opts, nats.MaxWait(bucketCreateWait))
	}
	js, err := conn.JetStream(opts...)
	if err != nil {
		return nil, err
	}
	return namedRequests{JetStreamContext: js, conn: conn, bucketCreateWait: bucketCreateWait, opts: &opts}, nil
}

func namedJetStream(conn *nats.Conn, js nats.JetStreamContext) servedJetStream {
	switch wrapped := js.(type) {
	case namedRequests:
		return wrapped
	case refusalReads:
		wrapped.servedJetStream = namedJetStream(conn, wrapped.servedJetStream)
		return wrapped
	case contextRequests:
		wrapped.servedJetStream = namedJetStream(conn, wrapped.servedJetStream)
		return wrapped
	}
	return namedRequests{JetStreamContext: js, conn: conn}
}

func unwatchedJetStream(js servedJetStream) servedJetStream {
	switch wrapped := js.(type) {
	case namedRequests:
		wrapped.unwatched = true
		return wrapped
	case refusalReads:
		wrapped.unwatched = true
		wrapped.servedJetStream = unwatchedJetStream(wrapped.servedJetStream)
		return wrapped
	case contextRequests:
		wrapped.servedJetStream = unwatchedJetStream(wrapped.servedJetStream)
		return wrapped
	}
	return js
}

var errNoTraceOptions = errors.New("the bus holds no options to build a traced copy of it")

func tracedJetStream(js nats.JetStreamContext, trace nats.ClientTrace) (servedJetStream, error) {
	switch wrapped := js.(type) {
	case namedRequests:
		if wrapped.opts != nil {
			traced, err := wrapped.conn.JetStream(append(slices.Clone(*wrapped.opts), trace)...)
			if err != nil {
				return nil, err
			}
			wrapped.JetStreamContext = traced
			return wrapped, nil
		}
	case contextRequests:
		traced, err := tracedJetStream(wrapped.servedJetStream, trace)
		if err != nil {
			return nil, err
		}
		wrapped.servedJetStream = traced
		return wrapped, nil
	}
	return nil, fmt.Errorf("bus: JetStream context %T: %w", js, errNoTraceOptions)
}

func jetStreamUnwatched(js nats.JetStreamContext) bool {
	switch wrapped := js.(type) {
	case namedRequests:
		return wrapped.unwatched
	case refusalReads:
		return wrapped.unwatched
	case contextRequests:
		return jetStreamUnwatched(wrapped.servedJetStream)
	}
	return false
}

type watchedRequestKey struct{}

func alreadyWatched(ctx context.Context) bool {
	watched, _ := ctx.Value(watchedRequestKey{}).(bool)
	return watched
}

func watchedRequest[T any](j namedRequests, ctx context.Context, call func() (T, error)) (T, error) {
	if j.unwatched || alreadyWatched(ctx) || ctx.Err() != nil {
		return call()
	}
	return watchedBy(j, ctx, clientOwning(j.conn), call)
}

func watchedBy[T any](j namedRequests, ctx context.Context, owner *Client, call func() (T, error)) (T, error) {
	if owner == nil {
		return call()
	}
	life := followedLife(j.conn)
	send := call
	var taken chan (<-chan struct{})
	if life == nil {
		taken = make(chan (<-chan struct{}), 1)
		send = func() (T, error) {
			var current <-chan struct{}
			if !j.conn.IsClosed() {
				current = lifeOf(j.conn).settled()
			}
			taken <- current
			return call()
		}
	}
	read := func() connWatch {
		life := life
		if taken != nil {
			life = <-taken
		}
		if connecting(j.conn) {
			return connWatch{client: owner, conn: j.conn, life: life}
		}
		watch, _ := watchOwnedConnection(j.conn)
		if life != nil && watch.conn == j.conn {
			watch.life = life
		}
		return watch
	}
	value, _, err := boundedBeside(ctx, owner.log, connWatch{}, owner.watchReadForTest(read), send)
	if ctx.Err() != nil && err == ctx.Err() {
		err = namedOn(ctx, j.conn, err)
	}
	return value, err
}

func namedCall[T any](j namedRequests, ctx context.Context, call func() (T, error)) (T, error) {
	value, err := watchedRequest(j, ctx, call)
	return value, namedOn(ctx, j.conn, err)
}

func namedWith[O any](j namedRequests, err error, opts []O) error {
	if err == nil {
		return nil
	}
	return namedOn(requestContext(opts), j.conn, err)
}

func requestContext[O any](opts []O) context.Context {
	for i := len(opts) - 1; i >= 0; i-- {
		if given, ok := any(opts[i]).(nats.ContextOpt); ok {
			if given.Context == nil {
				return context.Background()
			}
			return given.Context
		}
	}
	return context.Background()
}

func namedOn(ctx context.Context, conn *nats.Conn, err error) error {
	if err == nil || conn == nil || errors.Is(err, ErrReconnecting) || errors.Is(err, ErrRequestLostWithConnection) || refusedWhileReconnecting(err) {
		return reconnectingOn(conn, err)
	}
	beforeAnsweredStateRead(conn, err)
	if serverAnsweredRequest(err) {
		return err
	}
	ended := ctx.Err() != nil && errors.Is(err, ctx.Err())
	unsent := func() bool {
		switch conn.Status() {
		case nats.CONNECTED:
			return errors.Is(err, ErrNoServerVersion)
		case nats.DRAINING_SUBS, nats.DRAINING_PUBS, nats.CLOSED:
			return false
		default:
			return true
		}
	}
	reconnecting, answered := readWithin(ctx, unsent)
	if mayHaveGoneOut(err) {
		if answered && reconnecting {
			return fmt.Errorf("%w: %w", &connectionLost{client: clientOwning(conn)}, err)
		}
		return err
	}
	switch {
	case answered && !reconnecting:
		return Reconnecting(err)
	case !answered && ended:
		return reconnectingSend{refusal: err, conn: conn, seen: "the wait ended before NATS's connection state answered: " + err.Error()}
	case !answered:
		return reconnectingSend{refusal: err, conn: conn, seen: "NATS's connection state did not answer: " + err.Error()}
	case ended:
		return reconnectingSend{refusal: err, conn: conn, seen: ErrReconnecting.Error() + ": " + err.Error()}
	}
	return reconnectingSend{refusal: err, conn: conn}
}

func namedHeldOn(ctx context.Context, held bool, conn *nats.Conn, err error) error {
	if !held || err == nil {
		return namedOn(ctx, conn, err)
	}
	bounded, cancel := context.WithTimeout(ctx, ConnLockWait)
	defer cancel()
	return namedOn(bounded, conn, err)
}

func (j namedRequests) AddStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	return namedCall(j, requestContext(opts), func() (*nats.StreamInfo, error) {
		return j.JetStreamContext.AddStream(cfg, opts...)
	})
}

func (j namedRequests) createStream(cfg *nats.StreamConfig) (streamCreateOutcome, error) {
	return namedCall(j, context.Background(), func() (streamCreateOutcome, error) {
		if j.bucketCreateWait != 0 {
			return requestStreamCreate(j.conn, j.bucketCreateWait, cfg)
		}
		return createStream(j.JetStreamContext, cfg)
	})
}

func (j namedRequests) UpdateStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	return namedCall(j, requestContext(opts), func() (*nats.StreamInfo, error) {
		return j.JetStreamContext.UpdateStream(cfg, opts...)
	})
}

func (j namedRequests) streamInfoServed(stream string, opts ...nats.JSOpt) (servedStream, error) {
	ctx, cancel := j.servedContext(opts)
	defer cancel()
	return namedCall(j, ctx, func() (servedStream, error) { return readStreamServed(ctx, j.conn, stream) })
}

func (j namedRequests) updateStreamServed(cfg *nats.StreamConfig, settings servedSettings, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	if !settings.allowBatched {
		return j.UpdateStream(cfg, opts...)
	}
	ctx, cancel := j.servedContext(opts)
	defer cancel()
	return namedCall(j, ctx, func() (*nats.StreamInfo, error) { return updateStreamAllowingBatches(ctx, j.conn, cfg) })
}

func namedRead[T any](j namedRequests, opts []nats.JSOpt, read func(...nats.JSOpt) (T, error)) (T, error) {
	ctx := requestContext(opts)
	if ctx.Done() != nil && ctx.Err() == nil {
		opts = slices.Clone(opts)
		for i, opt := range opts {
			if req, ok := opt.(*nats.StreamInfoRequest); ok && req != nil {
				request := *req
				opts[i] = &request
			}
		}
	}
	return namedCall(j, ctx, func() (T, error) {
		value, _, err := Bounded(ctx, nil, func() (T, error) { return read(opts...) })
		return value, err
	})
}

func (j namedRequests) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	return namedRead(j, opts, func(opts ...nats.JSOpt) (*nats.StreamInfo, error) {
		info, err := j.JetStreamContext.StreamInfo(stream, opts...)
		if err == nil {
			err = RefuseOtherStream(stream, info.Config.Name)
		}
		if err != nil {
			return nil, err
		}
		return info, nil
	})
}

func (j namedRequests) StreamNameBySubject(subject string, opts ...nats.JSOpt) (string, error) {
	return namedRead(j, opts, func(opts ...nats.JSOpt) (string, error) {
		return j.JetStreamContext.StreamNameBySubject(subject, opts...)
	})
}

func (j namedRequests) AccountInfo(opts ...nats.JSOpt) (*nats.AccountInfo, error) {
	return namedRead(j, opts, j.JetStreamContext.AccountInfo)
}

func (j namedRequests) PurgeStream(stream string, opts ...nats.JSOpt) error {
	_, err := namedCall(j, requestContext(opts), func() (struct{}, error) {
		return struct{}{}, j.JetStreamContext.PurgeStream(stream, opts...)
	})
	return err
}

func (j namedRequests) DeleteStream(stream string, opts ...nats.JSOpt) error {
	_, err := namedCall(j, requestContext(opts), func() (struct{}, error) {
		return struct{}{}, j.JetStreamContext.DeleteStream(stream, opts...)
	})
	return err
}

func (j namedRequests) GetLastMsg(stream, subject string, opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
	return namedRead(j, opts, func(opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
		return messageOrError(func() (*nats.RawStreamMsg, error) { return j.JetStreamContext.GetLastMsg(stream, subject, opts...) })
	})
}

func (j namedRequests) AddConsumer(stream string, cfg *nats.ConsumerConfig, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	return namedCall(j, requestContext(opts), func() (*nats.ConsumerInfo, error) {
		return j.JetStreamContext.AddConsumer(stream, cfg, opts...)
	})
}

func (j namedRequests) UpdateConsumer(stream string, cfg *nats.ConsumerConfig, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	return namedCall(j, requestContext(opts), func() (*nats.ConsumerInfo, error) {
		return j.JetStreamContext.UpdateConsumer(stream, cfg, opts...)
	})
}

func (j namedRequests) ConsumerInfo(stream, consumer string, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	return namedRead(j, opts, func(opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
		return j.JetStreamContext.ConsumerInfo(stream, consumer, opts...)
	})
}

func (j namedRequests) DeleteConsumer(stream, consumer string, opts ...nats.JSOpt) error {
	_, err := namedCall(j, requestContext(opts), func() (struct{}, error) {
		return struct{}{}, j.JetStreamContext.DeleteConsumer(stream, consumer, opts...)
	})
	return err
}

func (j namedRequests) KeyValue(bucket string) (nats.KeyValue, error) {
	return namedCall(j, context.Background(), func() (nats.KeyValue, error) {
		kv, err := keyValueOnVersion(j.conn, func() (nats.KeyValue, error) { return j.JetStreamContext.KeyValue(bucket) })
		if err == nil {
			err = RefuseOtherStream("KV_"+bucket, "KV_"+kv.Bucket())
		}
		if err != nil {
			return nil, err
		}
		return kv, nil
	})
}

func (j namedRequests) CreateKeyValue(cfg *nats.KeyValueConfig) (nats.KeyValue, error) {
	return namedCall(j, context.Background(), func() (nats.KeyValue, error) {
		return keyValueOnVersion(j.conn, func() (nats.KeyValue, error) { return j.JetStreamContext.CreateKeyValue(cfg) })
	})
}

func keyValueOnVersion(conn *nats.Conn, call func() (nats.KeyValue, error)) (nats.KeyValue, error) {
	if conn != nil {
		if err := keyValueServer(conn); err != nil {
			return nil, err
		}
	}
	kv, err := call()
	return kv, noServerVersionRefusal(err)
}

func noServerVersionRefusal(err error) error {
	if err == nil || serverAnsweredRequest(err) || err.Error() != errKeyValueServerTooOld.Error() {
		return err
	}
	return fmt.Errorf("%w: %w", ErrNoServerVersion, err)
}

func (j namedRequests) Subscribe(subject string, handler nats.MsgHandler, opts ...nats.SubOpt) (*nats.Subscription, error) {
	sub, err := j.JetStreamContext.Subscribe(subject, handler, opts...)
	return sub, namedWith(j, err, opts)
}

func (j namedRequests) Publish(subject string, data []byte, opts ...nats.PubOpt) (*nats.PubAck, error) {
	return namedCall(j, requestContext(opts), func() (*nats.PubAck, error) {
		return j.JetStreamContext.Publish(subject, data, opts...)
	})
}

func (j namedRequests) PublishMsg(msg *nats.Msg, opts ...nats.PubOpt) (*nats.PubAck, error) {
	return namedCall(j, requestContext(opts), func() (*nats.PubAck, error) {
		return j.JetStreamContext.PublishMsg(msg, opts...)
	})
}

func reconnectWaitEnded(ctx context.Context) error {
	return fmt.Errorf("bus: %w: %w", ErrReconnecting, ctx.Err())
}

func endedUnsent(ctx context.Context, conn *nats.Conn) error {
	if conn == nil {
		return ctx.Err()
	}
	if reconnecting, answered := readWithin(ctx, func() bool { return connecting(conn) }); !answered || reconnecting {
		return reconnectWaitEnded(ctx)
	}
	return ctx.Err()
}

func awaitConnected(ctx context.Context, conn *nats.Conn) error {
	if conn == nil {
		return nil
	}
	err, answered := readWithin(ctx, func() error { return waitWhileConnecting(ctx, conn) })
	if !answered {
		return reconnectWaitEnded(ctx)
	}
	return err
}

func waitWhileConnecting(ctx context.Context, conn *nats.Conn) error {
	var rechecks clock.Clock
	for connecting(conn) {
		if ctx.Err() != nil {
			return reconnectWaitEnded(ctx)
		}
		changed := conn.StatusChanged(nats.CONNECTED, nats.CLOSED)
		if !connecting(conn) {
			conn.RemoveStatusListener(changed)
			return nil
		}
		if rechecks == nil {
			rechecks = clockOwning(conn)
		}
		recheck := rechecks.NewTimer(reconnectRecheck)
		select {
		case <-ctx.Done():
			recheck.Stop()
			conn.RemoveStatusListener(changed)
			return reconnectWaitEnded(ctx)
		case <-changed:
		case <-recheck.C():
		}
		recheck.Stop()
		conn.RemoveStatusListener(changed)
	}
	return nil
}

func readWithin[T any](ctx context.Context, read func() T) (value T, answered bool) {
	if ctx.Done() == nil {
		return read(), true
	}
	began := time.Now()
	answer := make(chan T, 1)
	go func() { answer <- read() }()
	select {
	case value = <-answer:
		return value, true
	case <-ctx.Done():
	}
	if rest := time.Duration(readFloor.Load()) - time.Since(began); rest > 0 {
		floor := time.NewTimer(rest)
		defer floor.Stop()
		select {
		case value = <-answer:
			return value, true
		case <-floor.C:
		}
	}
	select {
	case value = <-answer:
		return value, true
	default:
		return value, false
	}
}

var readFloor atomic.Int64

func init() { readFloor.Store(int64(ConnLockWait)) }

func subscribedWithin(ctx context.Context, subscribe func() (*nats.Subscription, error)) (*nats.Subscription, bool, error) {
	var (
		sub     *nats.Subscription
		err     error
		settled atomic.Bool
	)
	readWithin(ctx, func() struct{} {
		sub, err = subscribe()
		if !settled.CompareAndSwap(false, true) && err == nil {
			_ = sub.Unsubscribe()
		}
		return struct{}{}
	})
	if settled.CompareAndSwap(false, true) {
		return nil, false, nil
	}
	return sub, true, err
}

func endReplies(sub *nats.Subscription, replied bool) {
	if replied {
		_ = sub.Unsubscribe()
		return
	}
	go func() { _ = sub.Unsubscribe() }()
}

func connecting(conn *nats.Conn) bool {
	switch conn.Status() {
	case nats.CONNECTED, nats.DRAINING_SUBS, nats.DRAINING_PUBS, nats.CLOSED:
		return false
	default:
		return true
	}
}

func (j namedRequests) GetMsg(stream string, seq uint64, opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
	return namedRead(j, opts, func(opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
		message, err := messageOrError(func() (*nats.RawStreamMsg, error) { return j.JetStreamContext.GetMsg(stream, seq, opts...) })
		if err == nil && message.Sequence != seq {
			return nil, otherSequence(stream, seq, message.Sequence)
		}
		return message, err
	})
}

const noPointer = "runtime error: invalid memory address or nil pointer dereference"

func messageOrError(read func() (*nats.RawStreamMsg, error)) (message *nats.RawStreamMsg, err error) {
	defer func() {
		switch failure := recover().(type) {
		case nil:
		case runtime.Error:
			if failure.Error() != noPointer {
				panic(failure)
			}
			message, err = nil, fmt.Errorf("%w: nats.go took a message from an answer that holds none: %w", jetstream.ErrInvalidJetStreamResponse, failure)
		default:
			panic(failure)
		}
	}()
	return read()
}
