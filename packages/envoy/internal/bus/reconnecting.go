package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
)

// ErrReconnecting is wrapped by the error of a send made while nats.go connects or reconnects the
// connection the send would go on. Nothing of such a send was sent, and nothing of it is sent
// later: the client keeps no reconnect buffer (connect.go, options).
// A canceled wait to inspect or install the client's connection uses the same conservative
// classification: the client mutex prevented admission from establishing its state.
//
// Two errors wrap it. A send that waited for the connection (ensureConnWithContext for a publish
// or a request, Bounded for a bucket call a caller bounds by its deadline) and whose ctx ended
// first is `bus: NATS is reconnecting: context deadline exceeded`, which wraps ctx's error too. So
// is a bucket call whose ctx ended before it started while nats.go reconnects the connection
// (Bounded, endedUnsent). A send that did not wait, or that the connection dropped under after its
// wait, is `bus: NATS is reconnecting` (Reconnecting).
var ErrReconnecting = errors.New("NATS is reconnecting")

// reconnectingSend is a send nats.go refused while it connects or reconnects the connection:
// nats.ErrReconnectBufExceeded, which it answers to every publish then, since the client keeps no
// reconnect buffer, nats.ErrConnectionReconnecting, or any error a JetStream request returns while
// it does (namedOn). Its text is `bus: NATS is reconnecting`,
// ErrReconnecting's under this package's prefix, so a caller that wraps it adds no `bus:` of its
// own. The text of nats.ErrReconnectBufExceeded is `nats: outbound buffer limit exceeded`, and a
// reader of an answer or a log line reads that as a client that sent too much, where the bus is
// only reconnecting. It unwraps to nats.go's error, so a caller that reads that error, such as
// kvwatch's lostConnection or cistore's kvErrorLasts, reads it as nats.go's own.
type reconnectingSend struct {
	refusal error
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
//   - the census's sends through nats.go's jetstream package: the open of its durable
//     (SessionConsumers.OpenCensus), each of its fetches and the batch's own end
//     (CensusPull.Fetch), and each acknowledgement of a message it fetched (CensusMessage.Ack);
//   - a publish, JetStream or core, and a core request (Client.refused, window.unsent,
//     SessionConsumers.Publish);
//   - a call through a KV bucket's handles (kvAnswer, KeyValue.Status, KeyValue.ReadStreamState,
//     wrapKeyValue).
//
// A caller that sends through a nats.go handle none of these cover names its error with it too,
// such as kvwatch's delete of a watcher's consumer and cmd/listener's relay socket's publishes.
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

// namedRequests is a legacy JetStream context whose requests name their error (namedWith): each
// method below sends one or more JetStream API requests on the context's connection, and answers an
// error it returns while nats.go connects or reconnects that connection as the ErrReconnecting it
// is. It is the one place this package names the error of such a request, so no call through the
// context names it again. Every other method is the context's own: a publish names its own error
// (Client.refused, window.unsent). No path of this package calls a listing method, whose list
// answers no error: a start's migration lists the stream's consumers with a page request of its own,
// which returns each page's error (consumerNamesOn).
//
// conn is the connection the context sends on, whose state namedWith reads. operations is the bank
// each method counts its outcome in, once per call (countedOperation), under the fixed caller of
// the method: durable for a consumer's, kv for a bucket's, the account's info and a message get,
// stream_subjects for a stream's (docs/architecture.md, "JetStream API families and callers"). It
// is nil where nothing counts them: a context no client's bank observes, and one a refusalReads
// holds, which counts each call itself, so no call counts twice (withoutOperations).
type namedRequests struct {
	nats.JetStreamContext
	conn       *nats.Conn
	operations *JetStreamAPIBank
}

// JetStreamOn is conn's legacy JetStream context, built with opts, with its requests named
// (namedRequests). Every legacy JetStream context this package builds is built here. A caller
// outside the package that sends a request through a context of its own builds the context here
// too, so the request's error names a reconnect as every other does: the known-session store's
// lookup of its bucket (internal/session openKnownBucket), and each store that opens its bucket on
// a context of its own. The context carries the trace of the bank of the client that owns conn
// (JetStreamAPIBankOn, observedBy), and counts its operations' outcomes in that bank; on a
// connection whose client counts nothing it is built with opts alone.
func JetStreamOn(conn *nats.Conn, opts ...nats.JSOpt) (nats.JetStreamContext, error) {
	return jetStreamObservedBy(JetStreamAPIBankOn(conn), conn, opts...)
}

// namedJetStream is js, a context a caller handed this package, with its requests named
// (namedRequests); conn is the connection js sends on. A context that names them already is
// returned as it is: a namedRequests, or a context that reads the server's refusals over one
// (refusalReads), which is the shape of Client.JS's (Client.readsOwnRefusals over JetStreamOn's
// context). A refusalReads over a context that names nothing gets the names under its refusal
// reads, in the same order: so a refusal the server reports on the connection is returned as the
// server's answer (ErrPublishDenied, refusedBy) and is never named a reconnect, and a caller that
// then reads the refusals too (readsRefusals) finds them read already and adds nothing. A context
// built outside JetStreamOn carries no bank's trace, so the names put on it count no operation
// either.
func namedJetStream(conn *nats.Conn, js nats.JetStreamContext) nats.JetStreamContext {
	switch wrapped := js.(type) {
	case namedRequests:
		return js
	case refusalReads:
		wrapped.JetStreamContext = namedJetStream(conn, wrapped.JetStreamContext)
		return wrapped
	}
	return namedRequests{JetStreamContext: js, conn: conn}
}

// withoutOperations is js with its operation observers disabled, and the bank they counted in.
// An outer refusalReads counts the final result itself (readsRefusals, readsOwnRefusals), as does
// KeptRoleForLaneSubjectsBy when its caller supplies an operation caller. SDK traces and request
// behavior stay unchanged.
func withoutOperations(js nats.JetStreamContext) (nats.JetStreamContext, *JetStreamAPIBank) {
	switch wrapped := js.(type) {
	case namedRequests:
		bank := wrapped.operations
		wrapped.operations = nil
		return wrapped, bank
	case refusalReads:
		inner, bank := withoutOperations(wrapped.JetStreamContext)
		if wrapped.operations != nil {
			bank = wrapped.operations
		}
		wrapped.JetStreamContext, wrapped.operations = inner, nil
		return wrapped, bank
	case contextRequests:
		inner, bank := withoutOperations(wrapped.JetStreamContext)
		wrapped.JetStreamContext = inner
		return wrapped, bank
	}
	return js, nil
}

// namedWith is err, the answer of a request j made with opts, named by the state of j's connection
// (namedOn). The state is read within the request's own context (requestContext): the caller's
// bound on the request bounds the read too. A request made with no nats.Context, which only its
// context's MaxWait bounds, reads the state at once on the caller's goroutine.
func namedWith[O any](j namedRequests, err error, opts []O) error {
	if err == nil {
		return nil
	}
	return namedOn(requestContext(opts), j.conn, err)
}

// requestContext is the context nats.go makes a request with opts under: the one the last
// nats.Context among opts gives, since nats.go applies the options in order, and
// context.Background() when they give none. The callers that bound a legacy JetStream request by
// their own deadline give it that way: the takeover records' read (TakeoverRecords), the leader
// read of a key (KeyValue.GetFromLeader), the stream ensure's requests (requestsUnder), and
// callers outside this package, such as the listener's /healthz read of its durable.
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

// namedOn is err, the answer of a request made on conn, as the ErrReconnecting it is when the
// request was made while nats.go connects or reconnects conn: nats.go's refusal of its send
// (Reconnecting), or any error the request returns while conn reports that state. The state is
// read because nats.go answers some requests then with words of its own that say nothing true. It
// refuses a KV bucket's lookup and create before it sends anything: both first check the server's
// version, which a connection that is reconnecting does not report, and answer "nats: key-value
// requires at least server version 2.6.2". The create EnsureKeyValue makes in nats.go's place
// checks the version first too (createBucketStream), and its step names that refusal here
// (createBucket). And a request sent just before the connection dropped waits for a reply that
// never comes, and answers its caller's deadline. The error nats.go gave stays in the chain
// (reconnectingSend), so a caller that reads it still finds it. An error that is ErrReconnecting
// already is returned as it is, such as a wait for the connection that ended first
// (reconnectWaitEnded).
//
// A nil conn names nats.go's refusal alone and reads no state: connecting would panic on it. The
// one caller that can pass one is streamRead.wait, which passes its client's connection
// (Client.Connection). A client the constructors return holds a connection from the constructor
// on (install), and a replacement of a closed one installs another in its place
// (ensureConnWithContext), so only a Client built as a struct literal, as a test builds one,
// holds none. Every legacy context's conn is the connection it was built on or handed with.
//
// The read of conn's state waits for nats.go's connection lock, so it is made within ctx
// (readWithin). A read that has not answered by then was made while nats.go holds the lock through
// a reconnect's handshake, and err is named the ErrReconnecting it is, as for a read that answers
// that nats.go reconnects conn. Each caller passes the context its request was made under:
// requestConfirmed its own, streamRead.wait the one whose end it names, a legacy JetStream
// context's request the one its nats.Context option gives (namedWith), and createBucket its step's.
// A request made with none passes context.Background(), and the read is then made at once on the
// caller's goroutine.
//
// It is the one rule every place that names a request's error follows: a legacy JetStream context
// (namedRequests), a request this package builds itself (Client.requestConfirmed), a call that
// waits for such a request another call made (streamRead.wait), and the create of a bucket's
// stream, whose check of the server's version is no request of a context (createBucket).
func namedOn(ctx context.Context, conn *nats.Conn, err error) error {
	if err == nil || errors.Is(err, ErrReconnecting) || conn == nil {
		return Reconnecting(err)
	}
	if reconnecting, answered := connectingWithin(ctx, conn); answered && !reconnecting {
		return Reconnecting(err)
	}
	return reconnectingSend{refusal: err}
}

func (j namedRequests) AddStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	info, err := j.JetStreamContext.AddStream(cfg, opts...)
	return countedOperation(j.operations, CallerStreamSubjects, info, namedWith(j, err, opts))
}

func (j namedRequests) UpdateStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	info, err := j.JetStreamContext.UpdateStream(cfg, opts...)
	return countedOperation(j.operations, CallerStreamSubjects, info, namedWith(j, err, opts))
}

// namedRead bounds the call with the context in its options.
// It names the error as namedWith does, even when ctx ended before the call answered.
func namedRead[T any](j namedRequests, opts []nats.JSOpt, read func(...nats.JSOpt) (T, error)) (T, error) {
	ctx := requestContext(opts)
	if ctx.Done() != nil && ctx.Err() == nil {
		// The call can still be reading its options after the caller returns.
		opts = slices.Clone(opts)
		for i, opt := range opts {
			if req, ok := opt.(*nats.StreamInfoRequest); ok && req != nil {
				request := *req
				opts[i] = &request
			}
		}
	}
	value, _, err := Bounded(ctx, nil, func() (T, error) { return read(opts...) })
	return value, namedOn(ctx, j.conn, err)
}

func (j namedRequests) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	info, err := namedRead(j, opts, func(opts ...nats.JSOpt) (*nats.StreamInfo, error) {
		return j.JetStreamContext.StreamInfo(stream, opts...)
	})
	return countedOperation(j.operations, CallerStreamSubjects, info, err)
}

// AccountInfo reads the account's JetStream info: the first request of the create of a bucket's
// stream (createBucketStream).
func (j namedRequests) AccountInfo(opts ...nats.JSOpt) (*nats.AccountInfo, error) {
	info, err := namedRead(j, opts, j.JetStreamContext.AccountInfo)
	return countedOperation(j.operations, CallerKV, info, err)
}

func (j namedRequests) PurgeStream(stream string, opts ...nats.JSOpt) error {
	err := namedWith(j, j.JetStreamContext.PurgeStream(stream, opts...), opts)
	j.operations.operationReturned(CallerStreamSubjects, OperationAPI, err)
	return err
}

func (j namedRequests) GetLastMsg(stream, subject string, opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
	msg, err := namedRead(j, opts, func(opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
		return j.JetStreamContext.GetLastMsg(stream, subject, opts...)
	})
	return countedOperation(j.operations, CallerKV, msg, err)
}

func (j namedRequests) AddConsumer(stream string, cfg *nats.ConsumerConfig, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	info, err := j.JetStreamContext.AddConsumer(stream, cfg, opts...)
	return countedOperation(j.operations, CallerDurable, info, namedWith(j, err, opts))
}

func (j namedRequests) UpdateConsumer(stream string, cfg *nats.ConsumerConfig, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	info, err := j.JetStreamContext.UpdateConsumer(stream, cfg, opts...)
	return countedOperation(j.operations, CallerDurable, info, namedWith(j, err, opts))
}

func (j namedRequests) ConsumerInfo(stream, consumer string, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	info, err := namedRead(j, opts, func(opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
		return j.JetStreamContext.ConsumerInfo(stream, consumer, opts...)
	})
	return countedOperation(j.operations, CallerDurable, info, err)
}

func (j namedRequests) DeleteConsumer(stream, consumer string, opts ...nats.JSOpt) error {
	err := namedWith(j, j.JetStreamContext.DeleteConsumer(stream, consumer, opts...), opts)
	j.operations.operationReturned(CallerDurable, OperationAPI, err)
	return err
}

// KeyValue looks the bucket up: a STREAM.INFO of its stream, after a check of the server's version.
// The call takes no options, so it is made with no nats.Context.
func (j namedRequests) KeyValue(bucket string) (nats.KeyValue, error) {
	kv, err := j.JetStreamContext.KeyValue(bucket)
	return countedOperation(j.operations, CallerKV, kv, namedWith[nats.JSOpt](j, err, nil))
}

// CreateKeyValue creates the bucket: after a check of the server's version, the account's
// JetStream info, then its stream's create. The call takes no options, so it is made with no
// nats.Context.
func (j namedRequests) CreateKeyValue(cfg *nats.KeyValueConfig) (nats.KeyValue, error) {
	kv, err := j.JetStreamContext.CreateKeyValue(cfg)
	return countedOperation(j.operations, CallerKV, kv, namedWith[nats.JSOpt](j, err, nil))
}

// Subscribe binds or creates the subscription's consumer: a CONSUMER.INFO, and a CONSUMER.CREATE
// when it creates one.
func (j namedRequests) Subscribe(subject string, handler nats.MsgHandler, opts ...nats.SubOpt) (*nats.Subscription, error) {
	sub, err := j.JetStreamContext.Subscribe(subject, handler, opts...)
	return countedOperation(j.operations, CallerDurable, sub, namedWith(j, err, opts))
}

// reconnectWaitEnded classifies canceled connection admission as unavailable for a reconnect,
// including when a held client mutex prevents its state from being inspected.
// It wraps ErrReconnecting and ctx's error.
func reconnectWaitEnded(ctx context.Context) error {
	return fmt.Errorf("bus: %w: %w", ErrReconnecting, ctx.Err())
}

// endedUnsent is the error of a send on conn that was not sent because ctx had ended before it
// started: while nats.go connects or reconnects conn, the error of a wait for the connection that
// ctx ended (reconnectWaitEnded), since the send could not have gone then either and its caller
// is told why; and ctx's own error otherwise. A nil conn is no connection to wait for, and gives
// ctx's own error.
//
// The read of conn's state waits for nats.go's connection lock, so it is made through readWithin.
// ctx has ended, so the read gets ConnLockWait. When the read has not answered by then, nats.go
// holds the lock through a reconnect's handshake, and endedUnsent gives reconnectWaitEnded.
func endedUnsent(ctx context.Context, conn *nats.Conn) error {
	if conn == nil {
		return ctx.Err()
	}
	if reconnecting, answered := connectingWithin(ctx, conn); !answered || reconnecting {
		return reconnectWaitEnded(ctx)
	}
	return ctx.Err()
}

// awaitConnected returns once conn can take a send. A nil conn, a connected one, a draining one
// and a closed one return at once: a send on a closed connection fails on its own, and nothing
// waits it out. A connection nats.go is connecting or reconnecting is waited for, until it
// connects or closes, or until ctx ends, which returns reconnectWaitEnded. The wait reads the
// connection again at each of its status events (nats.Conn.StatusChanged) and at least every
// reconnectRecheck on the clock of the client that owns it (clockOwning), as
// ensureConnWithContext's wait does, rather than polling.
//
// Metadata acquisition keeps readWithin's context-end grace without leaving a
// reader behind. Listener registration and removal use local SDK state.
//
// It is ensureConnWithContext's wait for one connection alone. It is for a send on a handle that
// holds only its connection, a KV bucket's (Bounded): such a handle cannot dial a replacement,
// and the client that owns the connection does that.
func awaitConnected(ctx context.Context, conn *nats.Conn) error {
	if conn == nil {
		return nil
	}
	err, answered := readWithin(ctx, func(reading context.Context) (error, error) {
		return waitWhileConnecting(ctx, reading, conn)
	})
	if !answered {
		return reconnectWaitEnded(ctx)
	}
	return err
}

func waitWhileConnecting(ctx, reading context.Context, conn *nats.Conn) (error, error) {
	var rechecks clock.Clock
	state, err := conn.ConnectionStateWithContext(reading)
	for err == nil && stateConnecting(state.Status) {
		if ctx.Err() != nil {
			return reconnectWaitEnded(ctx), nil
		}
		// Register first so a connect between the two observations cannot be missed.
		changed := conn.StatusChanged(nats.CONNECTED, nats.CLOSED)
		state, err = conn.ConnectionStateWithContext(reading)
		if err != nil || !stateConnecting(state.Status) {
			conn.RemoveStatusListener(changed)
			return nil, err
		}
		if rechecks == nil {
			rechecks = clockOwning(conn)
		}
		recheck := rechecks.NewTimer(reconnectRecheck)
		select {
		case <-ctx.Done():
			recheck.Stop()
			conn.RemoveStatusListener(changed)
			return reconnectWaitEnded(ctx), nil
		case <-changed:
		case <-recheck.C():
		}
		recheck.Stop()
		conn.RemoveStatusListener(changed)
		state, err = conn.ConnectionStateWithContext(reading)
	}
	return nil, err
}

// The read's lock acquisition shares the old context-end grace, but runs on
// the caller so cancellation cannot leave a metadata worker behind.
func readWithin[T any](ctx context.Context, read func(context.Context) (T, error)) (value T, answered bool) {
	if ctx.Done() == nil {
		value, err := read(ctx)
		return value, err == nil
	}
	began := time.Now()
	floor := time.Duration(readFloor.Load())
	reading, cancel := context.WithCancel(context.WithoutCancel(ctx))
	finished, canceled := make(chan struct{}), make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(canceled)
		if rest := floor - time.Since(began); rest > 0 {
			timer := time.NewTimer(rest)
			defer timer.Stop()
			select {
			case <-finished:
				return
			case <-timer.C:
			}
		}
		cancel()
	})
	defer func() {
		close(finished)
		if !stop() {
			<-canceled
		}
		cancel()
	}()
	value, err := read(reading)
	return value, err == nil
}

// readFloor is how long readWithin waits for a read at the least, whatever its ctx does. It is
// ConnLockWait outside tests. A row that must have a read answer after its ctx ended, once a held
// handshake ends, raises it, since under the race detector a handshake can take longer than
// ConnLockWait to end once it is released.
var readFloor atomic.Int64

func init() { readFloor.Store(int64(ConnLockWait)) }

func endReplies(sub *nats.Subscription) {
	_ = sub.Unsubscribe()
}

func connectingWithin(ctx context.Context, conn *nats.Conn) (bool, bool) {
	state, answered := readWithin(ctx, conn.ConnectionStateWithContext)
	return stateConnecting(state.Status), answered
}

func connecting(conn *nats.Conn) bool {
	return stateConnecting(conn.Status())
}

func stateConnecting(status nats.Status) bool {
	switch status {
	case nats.CONNECTED, nats.DRAINING_SUBS, nats.DRAINING_PUBS, nats.CLOSED:
		return false
	default:
		return true
	}
}

// GetMsg is the stream message get of one sequence (KeyValue.GetRevisionFromLeader), named as
// GetLastMsg is.
func (j namedRequests) GetMsg(stream string, seq uint64, opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
	msg, err := namedRead(j, opts, func(opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
		return j.JetStreamContext.GetMsg(stream, seq, opts...)
	})
	return countedOperation(j.operations, CallerKV, msg, err)
}
