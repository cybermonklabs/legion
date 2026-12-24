package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
)

// ErrReconnecting is wrapped by the error of a send made while nats.go connects or reconnects the
// connection the send would go on. Nothing of such a send was sent, and nothing of it is sent
// later: the client keeps no reconnect buffer (connect.go, options).
//
// Two errors wrap it. A send that waited for the connection (ensureConnWithContext for a publish
// or a request, Bounded for a bucket call a caller bounds by its deadline) and whose ctx ended
// first is `bus: NATS is reconnecting: context deadline exceeded`, which wraps ctx's error too. So
// is a bucket call whose ctx ended before it started while nats.go reconnects the connection
// (Bounded, endedUnsent). A send that did not wait, or that the connection dropped under after its
// wait, is `bus: NATS is reconnecting` (Reconnecting).
var ErrReconnecting = errors.New("NATS is reconnecting")

type reconnectingSend struct {
	refusal error
	conn    *nats.Conn
}

func (e reconnectingSend) Error() string   { return "bus: " + ErrReconnecting.Error() }
func (e reconnectingSend) Unwrap() []error { return []error{ErrReconnecting, e.refusal} }

// Reconnecting names err as the ErrReconnecting it is when it is nats.go's refusal of a send while
// it connects or reconnects the connection (reconnectingSend), and returns any other err as it is.
// This package calls it once for each kind of send it makes, at the one place that kind is sent:
//   - a JetStream request through a legacy JetStream context (namedRequests), which also names
//     any error a request returns while the connection reconnects, and which wraps every such
//     context the package builds and every one a caller builds through it (JetStreamOn), and
//     every one a caller hands it (namedJetStream): the client's own, which Client.JS hands its
//     callers, the stream ensure's, the subject read's, the leader read of a key
//     (KeyValue.GetFromLeader), the known-session store's lookup of its bucket
//     (internal/session), and the contexts EnsureKeyValue, OpenKeyValue and SetKeyValueMaxAge are
//     handed;
//   - a JetStream API request this package builds itself (Client.requestConfirmed), which also
//     names any error a request returns while the connection reconnects (namedOn): every request
//     SessionConsumers sends - a consumer's info, create, update and delete, the consumer list
//     and the stream read - and each stored-message read (Client.NextStoredMessage,
//     Client.LastStoredMessage); and a SessionConsumers call that waits for a stream read another
//     call started (streamRead.wait);
//   - a session consumer's pull request (SessionPull.pull) and each answer to a message it pulled
//     (sessionAck);
//   - a publish, JetStream or core, and a core request (Client.refused, window.unsent,
//     SessionConsumers.Publish);
//   - a call through a KV bucket's handles (watchedOn): each call of a KeyValue, the open of its
//     jetstream handle (wrapKeyValue) and a watcher's stop (KeyWatcher.Stop); and a watcher's
//     create, which goes through no watchedOn (kvAnswer).
//
// A caller that sends through a nats.go handle none of these cover names its error with it too,
// such as cmd/listener's relay socket's publishes.
func Reconnecting(err error) error {
	return reconnectingOn(nil, err)
}

// reconnectingOn is Reconnecting for a send made on conn: the refusal carries conn, read from no
// state of nats.go's, as the places that wait for no connection lock name it (watchedOn,
// RequestOnConnectionWithoutWait).
func reconnectingOn(conn *nats.Conn, err error) error {
	if err == nil {
		return nil
	}
	var named reconnectingSend
	if errors.As(err, &named) {
		return err
	}
	if errors.Is(err, nats.ErrReconnectBufExceeded) || errors.Is(err, nats.ErrConnectionReconnecting) {
		return reconnectingSend{refusal: err, conn: conn}
	}
	return err
}

type namedRequests struct {
	nats.JetStreamContext
	conn             *nats.Conn
	bucketCreateWait time.Duration
	unwatched        bool
}

func (j namedRequests) connection() *nats.Conn { return j.conn }

// JetStreamOn is conn's legacy JetStream context, built with opts. Its requests name reconnects
// and, when a bus client owns conn, end an in-flight wait at that connection's loss
// (namedRequests). Every legacy JetStream context this package builds is built here; a caller
// outside the package that sends requests through its own context builds it here too.
func JetStreamOn(conn *nats.Conn, opts ...nats.JSOpt) (nats.JetStreamContext, error) {
	return jetStreamOn(conn, 0, opts...)
}

func jetStreamOn(conn *nats.Conn, bucketCreateWait time.Duration, opts ...nats.JSOpt) (nats.JetStreamContext, error) {
	if bucketCreateWait != 0 {
		opts = append(opts, nats.MaxWait(bucketCreateWait))
	}
	js, err := conn.JetStream(opts...)
	if err != nil {
		return nil, err
	}
	return namedRequests{JetStreamContext: js, conn: conn, bucketCreateWait: bucketCreateWait}, nil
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
	if err == nil || errors.Is(err, ErrReconnecting) || errors.Is(err, ErrRequestLostWithConnection) || conn == nil {
		return Reconnecting(err)
	}
	if reconnecting, answered := readWithin(ctx, func() bool { return connecting(conn) }); answered && !reconnecting {
		return Reconnecting(err)
	}
	return reconnectingSend{refusal: err, conn: conn}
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
		return j.JetStreamContext.StreamInfo(stream, opts...)
	})
}

// StreamNameBySubject reads the name of the stream whose subjects capture subject, a STREAM.NAMES
// request filtered by subject: sendStored's read of whether a stream will take a send no stream
// took (streamAssigned). Promoted from the legacy context, it would wait out its own bound through
// a drop that lost its reply. A refusalReads context passes it through to this method.
func (j namedRequests) StreamNameBySubject(subject string, opts ...nats.JSOpt) (string, error) {
	return namedRead(j, opts, func(opts ...nats.JSOpt) (string, error) {
		return j.JetStreamContext.StreamNameBySubject(subject, opts...)
	})
}

// AccountInfo reads the account's JetStream info: the first request of the create of a bucket's
// stream (createBucketStream).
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
		return j.JetStreamContext.GetLastMsg(stream, subject, opts...)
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

// KeyValue looks the bucket up: a STREAM.INFO of its stream, after a check of the server's version.
// The call takes no options, so it is made with no nats.Context.
func (j namedRequests) KeyValue(bucket string) (nats.KeyValue, error) {
	return namedCall(j, context.Background(), func() (nats.KeyValue, error) {
		return j.JetStreamContext.KeyValue(bucket)
	})
}

// CreateKeyValue creates the bucket: after a check of the server's version, the account's
// JetStream info, then its stream's create. The call takes no options, so it is made with no
// nats.Context.
func (j namedRequests) CreateKeyValue(cfg *nats.KeyValueConfig) (nats.KeyValue, error) {
	return namedCall(j, context.Background(), func() (nats.KeyValue, error) {
		return j.JetStreamContext.CreateKeyValue(cfg)
	})
}

// Subscribe binds or creates the subscription's consumer: a CONSUMER.INFO, and a CONSUMER.CREATE
// when it creates one.
func (j namedRequests) Subscribe(subject string, handler nats.MsgHandler, opts ...nats.SubOpt) (*nats.Subscription, error) {
	sub, err := j.JetStreamContext.Subscribe(subject, handler, opts...)
	return sub, namedWith(j, err, opts)
}

// PullSubscribe binds or creates the pull subscription's consumer: a CONSUMER.INFO, and a
// CONSUMER.CREATE when it creates one. nats.go makes that lookup on its own context with no
// nats.Context of the caller's, and for a bound pull subscription it takes a lookup that ran out
// of time as no error (nats.go@v1.55.0 js.go:1831-1855), so a drop that lost the lookup's reply
// would hold the call to the context's MaxWait and then bind with no consumer read. On a
// connection a bus client owns the watch ends the call at that loss instead (watchedRequest); on
// one no client owns nothing watches the call, and the lookup's bound is the legacy context's
// MaxWait, not the caller's context. nats.go also subscribes once the lookup has answered, whether
// or not the caller's context has ended, and unsubscribes such a subscription only on a goroutine
// of its own (:1946, :2072-2077), so a call whose context has ended by the moment it would start
// is not made: it answers that end, named as every request of j is (namedCall), with nothing sent
// and no subscription made. The call the watch leaves runs on and can still subscribe, a
// subscription no caller holds: whichever of the call and its caller ends second unsubscribes it,
// never on the caller's goroutine and never under the lock the two share, since nats.go's
// Unsubscribe takes the connection's lock, which a reconnect's handshake holds.
func (j namedRequests) PullSubscribe(subject, durable string, opts ...nats.SubOpt) (*nats.Subscription, error) {
	ctx := requestContext(opts)
	var mu sync.Mutex
	var made *nats.Subscription
	abandoned := false
	sub, err := namedCall(j, ctx, func() (*nats.Subscription, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		sub, err := j.JetStreamContext.PullSubscribe(subject, durable, opts...)
		mu.Lock()
		gone := abandoned
		if !gone {
			made = sub
		}
		mu.Unlock()
		if gone && sub != nil {
			_ = sub.Unsubscribe()
			return nil, err
		}
		return sub, err
	})
	if err != nil {
		mu.Lock()
		abandoned = true
		left := made
		mu.Unlock()
		if left != nil {
			go func() { _ = left.Unsubscribe() }()
		}
	}
	return sub, err
}

// Publish and PublishMsg wait for the stream's acknowledgement. sendStored reads publish refusals
// itself; these methods add only the watch and the shared reconnect name.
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

// GetMsg is the stream message get of one sequence (KeyValue.GetRevisionFromLeader), named as
// GetLastMsg is.
func (j namedRequests) GetMsg(stream string, seq uint64, opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
	return namedRead(j, opts, func(opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
		return j.JetStreamContext.GetMsg(stream, seq, opts...)
	})
}
