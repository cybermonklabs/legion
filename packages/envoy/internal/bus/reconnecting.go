package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
)

var ErrReconnecting = errors.New("NATS is reconnecting")

type reconnectingSend struct {
	refusal error
}

func (e reconnectingSend) Error() string   { return "bus: " + ErrReconnecting.Error() }
func (e reconnectingSend) Unwrap() []error { return []error{ErrReconnecting, e.refusal} }

func Reconnecting(err error) error {
	if err == nil {
		return nil
	}
	var named reconnectingSend
	if errors.As(err, &named) {
		return err
	}
	if errors.Is(err, nats.ErrReconnectBufExceeded) || errors.Is(err, nats.ErrConnectionReconnecting) {
		return reconnectingSend{refusal: err}
	}
	return err
}

type namedRequests struct {
	nats.JetStreamContext
	conn             *nats.Conn
	bucketCreateWait time.Duration
	unwatched        bool
	retained         *retainedWait
	covered          nats.JetStreamContext
	options          []nats.JSOpt
}

func (j namedRequests) connection() *nats.Conn { return j.conn }

func JetStreamOn(conn *nats.Conn, opts ...nats.JSOpt) (nats.JetStreamContext, error) {
	return jetStreamOn(conn, 0, opts...)
}

// JetStreamUntil retains one wall-clock end and the caller's cleanup lifetime.
// It adds no connection-loss or refusal watch to the native handle.
func JetStreamUntil(ctx context.Context, conn *nats.Conn, end clock.Deadline, opts ...nats.JSOpt) (nats.JetStreamContext, error) {
	wait := setWait{end: end}
	explicitNativeWait := suppliedOption[nats.MaxWait](opts) != 0
	coveredOpts := opts
	if !end.IsZero() && !explicitNativeWait {
		coveredOpts = append(slices.Clone(opts), nats.MaxWait(noEnd))
	}
	js, err := conn.JetStream(opts...)
	if err != nil {
		return nil, err
	}
	if end.IsZero() {
		return js, nil
	}
	covered, err := conn.JetStream(coveredOpts...)
	if err != nil {
		return nil, err
	}
	return namedRequests{
		JetStreamContext: js, covered: covered, conn: conn, unwatched: true,
		retained: &retainedWait{life: ctx, clock: clock.Real(), request: wait, bucket: wait, start: wait, jetstream: wait, explicitNativeWait: explicitNativeWait},
	}, nil
}

func jetStreamOn(conn *nats.Conn, bucketCreateWait time.Duration, opts ...nats.JSOpt) (nats.JetStreamContext, error) {
	options := opts
	if bucketCreateWait != 0 {
		opts = append(opts, nats.MaxWait(bucketCreateWait))
	}
	js, err := conn.JetStream(opts...)
	if err != nil {
		return nil, err
	}
	return namedRequests{JetStreamContext: js, conn: conn, bucketCreateWait: bucketCreateWait, options: options}, nil
}

func namedJetStream(conn *nats.Conn, js nats.JetStreamContext) nats.JetStreamContext {
	switch wrapped := js.(type) {
	case namedRequests:
		return js
	case refusalReads:
		wrapped.JetStreamContext = namedJetStream(conn, wrapped.JetStreamContext)
		return wrapped
	case contextRequests:
		wrapped.JetStreamContext = namedJetStream(conn, wrapped.JetStreamContext)
		return wrapped
	}
	return namedRequests{JetStreamContext: js, conn: conn}
}

func unwatchedJetStream(js nats.JetStreamContext) nats.JetStreamContext {
	switch wrapped := js.(type) {
	case namedRequests:
		wrapped.unwatched = true
		return wrapped
	case refusalReads:
		wrapped.unwatched = true
		wrapped.JetStreamContext = unwatchedJetStream(wrapped.JetStreamContext)
		return wrapped
	case contextRequests:
		wrapped.JetStreamContext = unwatchedJetStream(wrapped.JetStreamContext)
		return wrapped
	}
	return js
}

func jetStreamUnwatched(js nats.JetStreamContext) bool {
	switch wrapped := js.(type) {
	case namedRequests:
		return wrapped.unwatched
	case refusalReads:
		return wrapped.unwatched
	case contextRequests:
		return jetStreamUnwatched(wrapped.JetStreamContext)
	}
	return false
}

type watchedRequestKey struct{}

func alreadyWatched(ctx context.Context) bool {
	watched, _ := ctx.Value(watchedRequestKey{}).(bool)
	return watched
}

func watchedRequest[T any](j namedRequests, ctx context.Context, call func() (T, error)) (T, error) {
	bounded := func() (T, error) {
		if j.retained != nil {
			value, _, err := Bounded(ctx, nil, call)
			return value, err
		}
		return call()
	}
	if j.unwatched || alreadyWatched(ctx) || ctx.Err() != nil {
		return bounded()
	}
	owner := clientOwning(j.conn)
	if owner == nil {
		return bounded()
	}
	return watchedBy(j, ctx, owner, call)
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
	watch := read
	if owner.watchRead != nil {
		watch = func() connWatch { return owner.watchRead(read) }
	}
	value, _, err := boundedBeside(ctx, owner.log, connWatch{}, watch, send)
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
	if ctx := suppliedContext(opts); ctx != nil {
		return ctx
	}
	return context.Background()
}

func namedOn(ctx context.Context, conn *nats.Conn, err error) error {
	if err == nil || errors.Is(err, ErrReconnecting) || errors.Is(err, ErrRequestLostWithConnection) || conn == nil {
		return Reconnecting(err)
	}
	if reconnecting, answered := readWithin(ctx, func() bool { return connecting(conn) }); answered && !reconnecting {
		return Reconnecting(err)
	}
	return reconnectingSend{refusal: err}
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
	ctx, opts, cancel := namedOptions(j, opts)
	defer cancel()
	if j.retained != nil {
		cfg = copiedStreamConfig(cfg)
	}
	return namedCall(j, ctx, func() (*nats.StreamInfo, error) {
		return j.requests().AddStream(cfg, opts...)
	})
}

func (j namedRequests) createStream(cfg *nats.StreamConfig) (streamCreateOutcome, error) {
	ctx, cancel := j.opaqueContext()
	defer cancel()
	if j.retained != nil {
		cfg = copiedStreamConfig(cfg)
	}
	return namedCall(j, ctx, func() (streamCreateOutcome, error) {
		if j.bucketCreateWait != 0 {
			return requestStreamCreate(j.conn, j.bucketCreateWait, cfg)
		}
		return createStream(j.requests(), cfg)
	})
}

func (j namedRequests) UpdateStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	ctx, opts, cancel := namedOptions(j, opts)
	defer cancel()
	if j.retained != nil {
		cfg = copiedStreamConfig(cfg)
	}
	return namedCall(j, ctx, func() (*nats.StreamInfo, error) {
		return j.requests().UpdateStream(cfg, opts...)
	})
}

func namedRead[T any](j namedRequests, opts []nats.JSOpt, read func(...nats.JSOpt) (T, error)) (T, error) {
	ctx, opts, cancel := namedOptions(j, opts)
	defer cancel()
	if j.retained != nil {
		return namedCall(j, ctx, func() (T, error) { return read(opts...) })
	}
	if ctx.Done() != nil && ctx.Err() == nil {
		opts = copiedOptions(opts)
	}
	return namedCall(j, ctx, func() (T, error) {
		value, _, err := Bounded(ctx, nil, func() (T, error) { return read(opts...) })
		return value, err
	})
}

func (j namedRequests) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	return namedRead(j, opts, func(opts ...nats.JSOpt) (*nats.StreamInfo, error) {
		return j.requests().StreamInfo(stream, opts...)
	})
}

func (j namedRequests) StreamNameBySubject(subject string, opts ...nats.JSOpt) (string, error) {
	return namedRead(j, opts, func(opts ...nats.JSOpt) (string, error) {
		return j.requests().StreamNameBySubject(subject, opts...)
	})
}

func (j namedRequests) AccountInfo(opts ...nats.JSOpt) (*nats.AccountInfo, error) {
	return namedRead(j, opts, j.requests().AccountInfo)
}

func (j namedRequests) PurgeStream(stream string, opts ...nats.JSOpt) error {
	ctx, opts, cancel := namedOptions(j, opts)
	defer cancel()
	_, err := namedCall(j, ctx, func() (struct{}, error) {
		return struct{}{}, j.requests().PurgeStream(stream, opts...)
	})
	return err
}

func (j namedRequests) DeleteStream(stream string, opts ...nats.JSOpt) error {
	ctx, opts, cancel := namedOptions(j, opts)
	defer cancel()
	_, err := namedCall(j, ctx, func() (struct{}, error) {
		return struct{}{}, j.requests().DeleteStream(stream, opts...)
	})
	return err
}

func (j namedRequests) GetLastMsg(stream, subject string, opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
	return namedRead(j, opts, func(opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
		return j.requests().GetLastMsg(stream, subject, opts...)
	})
}

func (j namedRequests) AddConsumer(stream string, cfg *nats.ConsumerConfig, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	ctx, opts, cancel := namedOptions(j, opts)
	defer cancel()
	if j.retained != nil {
		cfg = copiedConsumerConfig(cfg)
	}
	return namedCall(j, ctx, func() (*nats.ConsumerInfo, error) {
		return j.requests().AddConsumer(stream, cfg, opts...)
	})
}

func (j namedRequests) UpdateConsumer(stream string, cfg *nats.ConsumerConfig, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	ctx, opts, cancel := namedOptions(j, opts)
	defer cancel()
	if j.retained != nil {
		cfg = copiedConsumerConfig(cfg)
	}
	return namedCall(j, ctx, func() (*nats.ConsumerInfo, error) {
		return j.requests().UpdateConsumer(stream, cfg, opts...)
	})
}

func (j namedRequests) ConsumerInfo(stream, consumer string, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	return namedRead(j, opts, func(opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
		return j.requests().ConsumerInfo(stream, consumer, opts...)
	})
}

func (j namedRequests) DeleteConsumer(stream, consumer string, opts ...nats.JSOpt) error {
	ctx, opts, cancel := namedOptions(j, opts)
	defer cancel()
	_, err := namedCall(j, ctx, func() (struct{}, error) {
		return struct{}{}, j.requests().DeleteConsumer(stream, consumer, opts...)
	})
	return err
}

func (j namedRequests) KeyValue(bucket string) (nats.KeyValue, error) {
	ctx, cancel := j.opaqueContext()
	defer cancel()
	kv, err := namedCall(j, ctx, func() (nats.KeyValue, error) {
		return j.requests().KeyValue(bucket)
	})
	return j.retainKeyValue(kv), err
}

func (j namedRequests) CreateKeyValue(cfg *nats.KeyValueConfig) (nats.KeyValue, error) {
	ctx, cancel := j.opaqueContext()
	defer cancel()
	if j.retained != nil {
		cfg = copiedKeyValueConfig(cfg)
	}
	kv, err := namedCall(j, ctx, func() (nats.KeyValue, error) {
		return j.requests().CreateKeyValue(cfg)
	})
	return j.retainKeyValue(kv), err
}

func (j namedRequests) Subscribe(subject string, handler nats.MsgHandler, opts ...nats.SubOpt) (*nats.Subscription, error) {
	if j.retained == nil {
		sub, err := j.JetStreamContext.Subscribe(subject, handler, opts...)
		return sub, namedWith(j, err, opts)
	}
	return j.subscribeUntil(opts, func(opts []nats.SubOpt) (*nats.Subscription, error) {
		return j.requests().Subscribe(subject, handler, opts...)
	})
}

func (j namedRequests) PullSubscribe(subject, durable string, opts ...nats.SubOpt) (*nats.Subscription, error) {
	if j.retained == nil {
		return j.JetStreamContext.PullSubscribe(subject, durable, opts...)
	}
	return j.subscribeUntil(opts, func(opts []nats.SubOpt) (*nats.Subscription, error) {
		return j.requests().PullSubscribe(subject, durable, opts...)
	})
}

func (j namedRequests) DeleteKeyValue(bucket string) error {
	if j.retained == nil {
		return j.JetStreamContext.DeleteKeyValue(bucket)
	}
	ctx, cancel := j.opaqueContext()
	defer cancel()
	_, err := namedCall(j, ctx, func() (struct{}, error) {
		return struct{}{}, j.requests().DeleteKeyValue(bucket)
	})
	return err
}

func (j namedRequests) Publish(subject string, data []byte, opts ...nats.PubOpt) (*nats.PubAck, error) {
	ctx, opts, cancel := publishOptions(j, opts)
	defer cancel()
	if j.retained != nil {
		data = slices.Clone(data)
	}
	return namedCall(j, ctx, func() (*nats.PubAck, error) {
		return j.requests().Publish(subject, data, opts...)
	})
}

func (j namedRequests) PublishMsg(msg *nats.Msg, opts ...nats.PubOpt) (*nats.PubAck, error) {
	ctx, opts, cancel := publishOptions(j, opts)
	defer cancel()
	if j.retained != nil {
		msg = copiedMessage(msg)
	}
	return namedCall(j, ctx, func() (*nats.PubAck, error) {
		return j.requests().PublishMsg(msg, opts...)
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
		return j.requests().GetMsg(stream, seq, opts...)
	})
}

func (j namedRequests) DeleteMsg(stream string, seq uint64, opts ...nats.JSOpt) error {
	if j.retained == nil {
		return j.JetStreamContext.DeleteMsg(stream, seq, opts...)
	}
	ctx, opts, cancel := namedOptions(j, opts)
	defer cancel()
	_, err := namedCall(j, ctx, func() (struct{}, error) {
		return struct{}{}, j.requests().DeleteMsg(stream, seq, opts...)
	})
	return err
}
