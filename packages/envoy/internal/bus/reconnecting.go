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
//   - a call through a KV bucket's handles (watchedOn): each call of a KeyValue, the open of its
//     jetstream handle (wrapKeyValue) and a watcher's stop (KeyWatcher.Stop); and a watcher's
//     create, which goes through no watchedOn (kvAnswer).
//
// A caller that sends through a nats.go handle none of these cover names its error with it too,
// such as cmd/listener's relay socket's publishes.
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

// namedRequests names a legacy JetStream request's reconnect error and ends an in-flight request
// at the loss of its connection. Subscribe alone keeps the durable bind's own bound. No path of
// this package calls a listing method, whose list answers no error: a start's migration lists the
// stream's consumers with a page request of its own, which returns each page's error
// (consumerNamesOn).
//
// conn is the connection the context sends on, whose state namedWith reads. bank is the bank the
// context's trace counts in (jetStreamObservedBy), named rather than found through conn, as a
// client's own context is built before the client owns conn (Client.jetStreamOn): a raw create
// counts its request there (createStream), and withoutOperations leaves it. operations is the bank
// each method counts its outcome in, once per call (countedOperation), under the fixed caller of
// the method: durable for a consumer's, kv for a bucket's, the account's info and a message get,
// stream_subjects for a stream's (docs/architecture.md, "JetStream API families and callers"). It
// is nil where nothing counts them: a context no client's bank observes, and one a refusalReads
// holds, which counts each call itself, so no call counts twice (withoutOperations).
// bucketCreateWait, where it is not zero, sends a copied bucket's create-only STREAM.CREATE as a
// raw request that waits that long (createStream, requestStreamCreate), which reads the did_create
// the legacy AddStream drops; the request takes the default API prefix, as every context built
// with it does (jetStreamObservedBy). unwatched is the stream ensure's mark (unwatchedJetStream).
type namedRequests struct {
	nats.JetStreamContext
	conn             *nats.Conn
	bank             *JetStreamAPIBank
	operations       *JetStreamAPIBank
	bucketCreateWait time.Duration
	unwatched        bool
}

func (j namedRequests) connection() *nats.Conn { return j.conn }

// JetStreamOn is conn's legacy JetStream context, built with opts. Its requests name reconnects
// and, when a bus client owns conn, end an in-flight wait at that connection's loss
// (namedRequests). Every legacy JetStream context this package builds is built here; a caller
// outside the package that sends requests through its own context builds it here too: the
// known-session store's lookup of its bucket (internal/session openKnownBucket), and each store
// that opens its bucket on a context of its own. The context carries the trace of the bank of the
// client that owns conn (JetStreamAPIBankOn, observedBy), and counts its operations' outcomes in
// that bank; on a connection whose client counts nothing it is built with opts alone.
func JetStreamOn(conn *nats.Conn, opts ...nats.JSOpt) (nats.JetStreamContext, error) {
	return jetStreamObservedBy(JetStreamAPIBankOn(conn), conn, 0, opts...)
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
	case contextRequests:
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

// unwatchedJetStream leaves the stream ensure's own context and hang guard in charge of its
// requests. The marker belongs to the context, since some ensure calls pass no nats.Context.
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

// watchedRequest takes no pre-send reconnect wait: nats.go still refuses a request made while it
// reconnects at once, and namedOn keeps that refusal ErrReconnecting. Both the watch's reads of
// nats.go and the call run beside the wait, so a held handshake cannot hold the caller past ctx.
//
// The connection's life is taken before the send, on the caller's goroutine, when something
// already follows the connection (followedLife), which reads no state of nats.go's. The goroutine
// beside the call that takes the rest of the watch can run only after the call has sent its
// request and the connection has dropped. Without that life it found the drop already made, took
// the connection for one down before the send, and left a request the drop had lost to wait out
// its own bound. A connection nats.go is connecting when that goroutine runs is waited for beside
// that life alone, so its end is the loss, whether or not it has ended by then: nats.go marks the
// connection reconnecting in the same hold of its lock in which it hands its report of the drop to
// the life's listener (nats.go@v1.55.0 nats.go:3653-3661, 6903-6909), and the life ends only once
// the drain takes that report (connLife.drain), so a goroutine that reads the connection
// reconnecting can still find the life current. A call made while the connection is down is
// waited for the same way, since nothing tells it from a call the drop cut off: it answers nats.go's
// refusal of its send (the client keeps no reconnect buffer), with its reconnect name, when that
// refusal comes first, and the loss when the life it took ends first. The life can end first when
// the call took it in the drain's lag after a drop, and when a reconnect attempt whose handshake
// fails reports the connection reconnecting again while the call's send waits for nats.go's lock,
// which nats.go holds through the attempt (nats.go@v1.55.0 nats.go:3554-3587). Either answer comes
// without the call's own bound; the loss says the request may have been sent, though nothing was,
// and its caller answers it as it answers any loss. A client follows each connection it installs
// (followStatus), but a call can come before that follow has registered the connection's life
// (lifeOf): the install of a background dial follows its connection on a goroutine of its own, and
// the install of a replacement for a closed connection follows it only once the replacement is
// already the client's connection, within its caller's context, which can end first. A connection
// nothing follows gives the caller's goroutine no life to take, and following it waits for
// nats.go's connection lock (lifeOf). So the call's own goroutine follows it and takes its life
// right before the send, and hands that life to the goroutine that reads the watch, which waits
// for it: until the call has taken it, the call has sent nothing, and the caller's wait is still
// bounded by ctx. A call on a connection nats.go has closed takes no life, since no report of
// nats.go's ends a closed connection's life: while the client still serves with that connection,
// the watch follows it as watchOwnedConnection reads it, and nats.go's answer for the close is the
// loss (closedUnder); a connection the client has replaced is owned by no client, and a call on it
// is made with no watch. Otherwise the watch the goroutine takes follows the life taken before the
// send.
func watchedRequest[T any](j namedRequests, ctx context.Context, call func() (T, error)) (T, error) {
	if j.unwatched || alreadyWatched(ctx) || ctx.Err() != nil {
		return call()
	}
	return watchedBy(j, ctx, clientOwning(j.conn), call)
}

// watchedBy is watchedRequest once owner, the client that owns j's connection (clientOwning), has
// been read: call as it is when no client owns it. watchedOn reads the owner itself, since it
// compares it with the client its handle was built on.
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
				current = lifeOf(j.conn).current()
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
	value, _, err := boundedBeside(ctx, owner.log, watch, send)
	// The outer wait can reach ctx's end before the inner named request does. Keep that
	// request's reconnect name too, without renaming a server refusal read above it.
	if ctx.Err() != nil && err == ctx.Err() {
		err = namedOn(ctx, j.conn, err)
	}
	return value, err
}

func namedCall[T any](j namedRequests, ctx context.Context, call func() (T, error)) (T, error) {
	value, err := watchedRequest(j, ctx, call)
	return value, namedOn(ctx, j.conn, err)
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
// (reconnectWaitEnded), and so is a request lost with its connection
// (ErrRequestLostWithConnection), which reads no state: the loss is known, nats.go having reported
// the connection dropped, and the request may have reached the server, which ErrReconnecting says
// no send did. A read of the state then would also wait for nats.go's connection lock, which
// nats.go holds through the reconnect's handshake, and hold the request past its loss.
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
	if err == nil || errors.Is(err, ErrReconnecting) || errors.Is(err, ErrRequestLostWithConnection) || conn == nil {
		return Reconnecting(err)
	}
	if reconnecting, answered := readWithin(ctx, func() bool { return connecting(conn) }); answered && !reconnecting {
		return Reconnecting(err)
	}
	return reconnectingSend{refusal: err}
}

func (j namedRequests) AddStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	info, err := namedCall(j, requestContext(opts), func() (*nats.StreamInfo, error) {
		return j.JetStreamContext.AddStream(cfg, opts...)
	})
	return countedOperation(j.operations, CallerStreamSubjects, info, err)
}

// createStream names the error of a copied bucket's STREAM.CREATE, including when the
// underlying context offers only the legacy AddStream. Either send is made through namedCall, as
// every other request of j is, so the loss of j's connection ends a create still in flight
// (watchedRequest).
func (j namedRequests) createStream(cfg *nats.StreamConfig) (streamCreateOutcome, error) {
	outcome, err := namedCall(j, context.Background(), func() (streamCreateOutcome, error) {
		if j.bucketCreateWait != 0 {
			return requestStreamCreate(j.conn, j.bank, j.bucketCreateWait, cfg)
		}
		return createStream(j.JetStreamContext, cfg)
	})
	return countedOperation(j.operations, CallerStreamSubjects, outcome, err)
}

func (j namedRequests) UpdateStream(cfg *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	info, err := namedCall(j, requestContext(opts), func() (*nats.StreamInfo, error) {
		return j.JetStreamContext.UpdateStream(cfg, opts...)
	})
	return countedOperation(j.operations, CallerStreamSubjects, info, err)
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
	return namedCall(j, ctx, func() (T, error) {
		value, _, err := Bounded(ctx, nil, func() (T, error) { return read(opts...) })
		return value, err
	})
}

func (j namedRequests) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	info, err := namedRead(j, opts, func(opts ...nats.JSOpt) (*nats.StreamInfo, error) {
		return j.JetStreamContext.StreamInfo(stream, opts...)
	})
	return countedOperation(j.operations, CallerStreamSubjects, info, err)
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
	info, err := namedRead(j, opts, j.JetStreamContext.AccountInfo)
	return countedOperation(j.operations, CallerKV, info, err)
}

func (j namedRequests) PurgeStream(stream string, opts ...nats.JSOpt) error {
	_, err := namedCall(j, requestContext(opts), func() (struct{}, error) {
		return struct{}{}, j.JetStreamContext.PurgeStream(stream, opts...)
	})
	j.operations.operationReturned(CallerStreamSubjects, OperationAPI, err)
	return err
}

func (j namedRequests) DeleteStream(stream string, opts ...nats.JSOpt) error {
	_, err := namedCall(j, requestContext(opts), func() (struct{}, error) {
		return struct{}{}, j.JetStreamContext.DeleteStream(stream, opts...)
	})
	return err
}

func (j namedRequests) GetLastMsg(stream, subject string, opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
	msg, err := namedRead(j, opts, func(opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
		return j.JetStreamContext.GetLastMsg(stream, subject, opts...)
	})
	return countedOperation(j.operations, CallerKV, msg, err)
}

func (j namedRequests) AddConsumer(stream string, cfg *nats.ConsumerConfig, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	info, err := namedCall(j, requestContext(opts), func() (*nats.ConsumerInfo, error) {
		return j.JetStreamContext.AddConsumer(stream, cfg, opts...)
	})
	return countedOperation(j.operations, CallerDurable, info, err)
}

func (j namedRequests) UpdateConsumer(stream string, cfg *nats.ConsumerConfig, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	info, err := namedCall(j, requestContext(opts), func() (*nats.ConsumerInfo, error) {
		return j.JetStreamContext.UpdateConsumer(stream, cfg, opts...)
	})
	return countedOperation(j.operations, CallerDurable, info, err)
}

func (j namedRequests) ConsumerInfo(stream, consumer string, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	info, err := namedRead(j, opts, func(opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
		return j.JetStreamContext.ConsumerInfo(stream, consumer, opts...)
	})
	return countedOperation(j.operations, CallerDurable, info, err)
}

func (j namedRequests) DeleteConsumer(stream, consumer string, opts ...nats.JSOpt) error {
	_, err := namedCall(j, requestContext(opts), func() (struct{}, error) {
		return struct{}{}, j.JetStreamContext.DeleteConsumer(stream, consumer, opts...)
	})
	j.operations.operationReturned(CallerDurable, OperationAPI, err)
	return err
}

// KeyValue looks the bucket up: a STREAM.INFO of its stream, after a check of the server's version.
// The call takes no options, so it is made with no nats.Context.
func (j namedRequests) KeyValue(bucket string) (nats.KeyValue, error) {
	kv, err := namedCall(j, context.Background(), func() (nats.KeyValue, error) {
		return j.JetStreamContext.KeyValue(bucket)
	})
	return countedOperation(j.operations, CallerKV, kv, err)
}

// CreateKeyValue creates the bucket: after a check of the server's version, the account's
// JetStream info, then its stream's create. The call takes no options, so it is made with no
// nats.Context.
func (j namedRequests) CreateKeyValue(cfg *nats.KeyValueConfig) (nats.KeyValue, error) {
	kv, err := namedCall(j, context.Background(), func() (nats.KeyValue, error) {
		return j.JetStreamContext.CreateKeyValue(cfg)
	})
	return countedOperation(j.operations, CallerKV, kv, err)
}

// Subscribe binds or creates the subscription's consumer: a CONSUMER.INFO, and a CONSUMER.CREATE
// when it creates one.
func (j namedRequests) Subscribe(subject string, handler nats.MsgHandler, opts ...nats.SubOpt) (*nats.Subscription, error) {
	sub, err := j.JetStreamContext.Subscribe(subject, handler, opts...)
	return countedOperation(j.operations, CallerDurable, sub, namedWith(j, err, opts))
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

// reconnectWaitEnded is the error of a wait for a connection nats.go is reconnecting whose ctx
// ended first. It wraps ErrReconnecting and ctx's error.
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
	if reconnecting, answered := readWithin(ctx, func() bool { return connecting(conn) }); !answered || reconnecting {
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
// Each read of conn's state, and each registration and removal of the status listener, waits for
// nats.go's connection lock. nats.go holds that lock through a reconnect's dial and handshake, up
// to the attempt's connect timeout (connectTimeout, 5 s). So the wait runs on a goroutine of its
// own, and awaitConnected waits for it only within ctx (readWithin). When ctx ends while the wait
// is still in one of those calls, nats.go is reconnecting conn, and awaitConnected returns
// reconnectWaitEnded. When ctx ends less than ConnLockWait after the start, awaitConnected waits
// until ConnLockWait has passed: a connection whose lock is free answers in that time.
//
// It is ensureConnWithContext's wait for one connection alone. It is for a send on a handle that
// holds only its connection, a KV bucket's (Bounded): such a handle cannot dial a replacement,
// and the client that owns the connection does that.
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

// waitWhileConnecting is awaitConnected's wait, on the goroutine readWithin starts. It removes each
// status listener it registers before it returns. When awaitConnected has returned without its
// answer, it goes on until nats.go lets its connection lock go, then finds ctx ended and returns.
// It finds the clock its recheck runs on once it first waits.
func waitWhileConnecting(ctx context.Context, conn *nats.Conn) error {
	var rechecks clock.Clock
	for connecting(conn) {
		if ctx.Err() != nil {
			return reconnectWaitEnded(ctx)
		}
		// The listener is registered before the status is read again, so a connect that lands in
		// between is either read here or sent to the listener.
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

// readWithin runs read, a call that waits for nats.go's connection lock, on a goroutine of its own,
// and waits for its answer until ctx ends. answered is false when read has not answered by then.
// nats.go holds that lock for microseconds to read or write a frame, and through a whole reconnect
// attempt, its dial and its handshake, up to the attempt's connect timeout (connectTimeout, 5 s).
// A write to a slow socket also holds the lock, for as long as the write takes, and without the
// lock nothing tells a read held past ctx by such a write from one held by a reconnect's handshake.
//
// It is the one rule for every read of a connection's state that a caller's ctx bounds: Bounded's
// and BoundedOn's (awaitConnected, endedUnsent), the client's wait for a connection
// (ensureConnWithContext), a core publish's reads before and after its send (publishConfirmed,
// confirmPublished), a window request's read before its send, which its own deadline bounds
// (window.observeToSend), a request's read of the connection it watches for a loss and its
// registration of that connection's status listener (watchConnectionWithin: requestConfirmed,
// RequestCore, RequestOnConnection), the read that names a request's error (namedOn), the read
// of the connection's advertised max payload (advertisedMaxPayload) by a publish before its send
// (checkEnvelopePayload) and by the early check of an envelope past the cached limit
// (TooLargeToPublish), and the marker gate's reads by a consumer call before its send
// (markerUnreadWithin) and by a registration that opens the gate (OpenMarker).
//
// The wait lasts at least ConnLockWait from the start (readFloor), whatever ctx does. A read with
// the lock free answers in that time, so a ctx that has ended already, or that ends a moment after
// the start, still gets the read's answer. So a caller can answer up to ConnLockWait (100 ms) after
// its ctx ended, for each such read it makes once ctx has ended. A ctx that can never end
// (context.Background) bounds nothing: read is then made on the caller's goroutine, as it would be
// without readWithin.
//
// A read that has not answered in time is left running, since nothing stops a wait for nats.go's
// lock: it goes on until nats.go lets the lock go. Its answer goes to a channel with room for one,
// which nothing reads then. So the goroutine never blocks on its send, and it writes nothing that
// its caller reads after readWithin has returned.
//
// Some calls that take nats.go's lock stay on the caller's goroutine, with no bound but nats.go's.
// nats.go takes the lock before it starts any timer of the call's or waits on its context, so a
// timeout or a nats.Context passed to such a call bounds only what follows the lock:
//   - a core publish and its flush (publishConfirmed, confirmFlushed), a window's request publish
//     (window.request) and its probe's flush (window.Probe). A send left running could still go out
//     after its caller was told it did not;
//   - the subscribe of a request's reply inbox (requestConfirmedOn, RequestCore, window.request,
//     StartRequestStoredTo), a legacy JetStream Subscribe, and the unsubscribe of an inbox a reply
//     answered (endReplies);
//   - an unwatched legacy JetStream call with no context that can end, including its read of the
//     connection's state (namedOn). Owned requests otherwise wait beside their connection's watch
//     (watchedRequest), and a forward takes its watch within ctx (watchConnectionWithin);
//   - SubOK, CoreSubOK and a recovery's subscriptionsHealthy, which hold no lock of the client's
//     across the read (connOpen). Connected reads no state of nats.go's at all
//     (Client.ConnectedConn).
//
// Each send and subscribe is made right after a read found the connection connected, so it waits
// for a handshake only when the connection drops and nats.go begins an attempt within those few
// microseconds; a write to a slow socket holds the lock for as long as that write takes.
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
	// select picks at random among ready cases, so an answer that came with the end is read here.
	select {
	case value = <-answer:
		return value, true
	default:
		return value, false
	}
}

// readFloor is how long readWithin waits for a read at the least, whatever its ctx does. It is
// ConnLockWait outside tests. A row that must have a read answer after its ctx ended, once a held
// handshake ends, raises it, since under the race detector a handshake can take longer than
// ConnLockWait to end once it is released.
var readFloor atomic.Int64

func init() { readFloor.Store(int64(ConnLockWait)) }

// endReplies unsubscribes sub, the reply inbox of a request whose wait has ended. The unsubscribe
// waits for nats.go's connection lock. replied says a reply answered the request over a live link
// a moment ago: the request's wait took the reply, and the connection is still in the life the
// inbox was subscribed in (connLife). A window's request reads the window's life
// (window.current); a request of the client's own reads the life it took before its subscribe
// (requestConfirmedOn, RequestCore, PendingForward.Wait). Such a request unsubscribes at once on
// the caller's goroutine. Any other request - one whose wait ended with no reply, at its caller's
// bound, at a refusal or at the connection's loss, or took its reply once the connection had
// changed - may end while nats.go holds that lock through a reconnect's handshake, so it
// unsubscribes on a goroutine of its own and its caller answers at once. That goroutine ends when
// nats.go lets the lock go; until then the inbox can take a late reply, which nothing reads.
func endReplies(sub *nats.Subscription, replied bool) {
	if replied {
		_ = sub.Unsubscribe()
		return
	}
	go func() { _ = sub.Unsubscribe() }()
}

// connecting reports whether nats.go is connecting conn for the first time or reconnecting it: the
// states in which it refuses every publish (nats.ErrReconnectBufExceeded). It reads conn's status,
// which waits for nats.go's connection lock (readWithin says when it is held).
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
	msg, err := namedRead(j, opts, func(opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
		return j.JetStreamContext.GetMsg(stream, seq, opts...)
	})
	return countedOperation(j.operations, CallerKV, msg, err)
}
