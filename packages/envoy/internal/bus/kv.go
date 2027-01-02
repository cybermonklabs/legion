package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
)

type KeyValue struct {
	legacy          nats.KeyValue
	watch           jetstream.KeyValue
	streams         jetstream.JetStream
	owner           *Client
	noStreamWait    time.Duration
	sends           Sent
	createConfirmed bool
	defaultWait     time.Duration
	guard           *KeyGuard
}

// KeyGuard says whether its caller may read or write the record of key now, and why not.
type KeyGuard func(key string) error

// WithKeyGuard is kv with guard asked before Get and each read of a key's newest record at the leader, and
// by each method that writes or deletes, but DeleteThrough, right before it sends: one that waited for its
// connection asks after the wait. A refusal is the call's error, and nothing was written. No other call of
// kv asks guard, a watch and a scan of the bucket included.
func (kv KeyValue) WithKeyGuard(guard KeyGuard) KeyValue {
	kv.guard = nil
	if guard != nil {
		kv.guard = &guard
	}
	return kv
}

func (kv KeyValue) guarded(key string) error {
	if kv.guard == nil {
		return nil
	}
	return (*kv.guard)(key)
}

func (kv KeyValue) DefaultWait() time.Duration {
	return kv.defaultWait
}

const RequestTimeout = 10 * time.Second

func WithBucketReadTimeout(d time.Duration) ConnectOption {
	return clientOption(func(o *connectOpts) { o.bucketReadTimeout = d })
}

func WithJetStreamDefaultTimeout(d time.Duration) ConnectOption {
	return clientOption(func(o *connectOpts) { o.jetStreamDefaultTimeout = d })
}

func (c *Client) jetStreamOptions() []jetstream.JetStreamOpt {
	var wait time.Duration
	if c != nil {
		wait = c.jetStreamDefaultTimeout
	}
	if wait <= 0 {
		wait = c.jetStreamWait()
	}
	if wait <= 0 {
		return nil
	}
	return []jetstream.JetStreamOpt{jetstream.WithDefaultTimeout(wait)}
}

func OpenKeyValue(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, bucket string) (KeyValue, error) {
	return openExisting(ctx, conn, js, bucket)
}

func OpenKeyValueWaiting(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, bucket string, wait time.Duration) (KeyValue, error) {
	kv, err := openExisting(ctx, conn, js, bucket, jetstream.WithDefaultTimeout(wait))
	if err != nil {
		return KeyValue{}, err
	}
	kv.defaultWait = wait
	return kv, nil
}

func openExisting(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, bucket string, opts ...jetstream.JetStreamOpt) (KeyValue, error) {
	js = readsRefusals(conn, namedJetStream(conn, js))
	kv, _, err := Bounded(ctx, conn, func() (nats.KeyValue, error) { return js.KeyValue(bucket) })
	eventline.APIError("openExisting", "STREAM.INFO", err)
	if err != nil {
		return KeyValue{}, err
	}
	handle, err := wrapKeyValue(ctx, conn, kv, false, oneSend, openOnly, opts...)
	eventline.APIError("openExisting", "STREAM.INFO", err)
	return handle, err
}

func WrapKeyValue(conn *nats.Conn, kv nats.KeyValue) (KeyValue, error) {
	handle, err := wrapKeyValue(context.Background(), conn, kv, false, oneSend, openOnly)
	eventline.APIError("WrapKeyValue", "STREAM.INFO", err)
	return handle, err
}

const (
	startSendsAgain = true
	oneSend         = false
)

func wrapKeyValue(ctx context.Context, conn *nats.Conn, kv nats.KeyValue, created, sendAgain bool, mode bucketOpen, opts ...jetstream.JetStreamOpt) (KeyValue, error) {
	logger := loggerOwning(conn)
	owner := clientOwning(conn)
	js, err := jetstream.New(conn, append(owner.jetStreamOptions(), opts...)...)
	if err != nil {
		return KeyValue{}, err
	}
	request := "KV_" + kv.Bucket() + " handle open"
	if owner != nil && owner.streamMessageReads {
		kv, err = newStreamMessageReads(owner, conn, kv)
		if err != nil {
			return KeyValue{}, err
		}
	}
	open := func() (jetstream.KeyValue, error) {
		ctx, cancel := clock.WithShownTimeout(owner.ownClock(), ctx, owner.ownBucketReadTimeout())
		defer cancel()
		subjects := []string{jsAPI("STREAM.INFO", "KV_"+kv.Bucket())}
		send := func() (jetstream.KeyValue, error) {
			return watchedOn(context.Background(), owner, conn, func() (jetstream.KeyValue, error) { return js.KeyValue(ctx, kv.Bucket()) })
		}
		watch, err := refusedByMatch(owner, conn, subjectIn(subjects), send, nil, subjects...)
		_, err = answeredDefinitely(ctx, definiteOwner(owner, conn), struct{}{}, err, func(ctx context.Context, nc *nats.Conn) (struct{}, error) {
			other, err := jetstream.New(nc, append(owner.jetStreamOptions(), opts...)...)
			if err != nil {
				return struct{}{}, fmt.Errorf("%w: %w", errNoDefiniteAnswer, err)
			}
			_, err = other.KeyValue(ctx, kv.Bucket())
			return struct{}{}, err
		})
		if err == nil && watch == nil {
			return send()
		}
		return watch, err
	}
	if sendAgain {
		send := open
		open = func() (jetstream.KeyValue, error) { return readAgain(ctx, logger, request, readLimitOf(ctx), send) }
	}
	var watch jetstream.KeyValue
	if created {
		watch, err = awaitBucketApplied(ctx, logger, kv.Bucket(), BucketMissing, open)
	} else {
		watch, err = open()
	}
	if err == nil {
		err = RefuseOtherStream("KV_"+kv.Bucket(), "KV_"+watch.Bucket())
	}
	if err != nil {
		err = (refusalReads{conn: conn, createsMissing: mode != openOnly}).missing("KV_"+kv.Bucket(), err)
		return KeyValue{}, fmt.Errorf("open the jetstream handle of KV bucket %s: %w", kv.Bucket(), err)
	}
	opened := KeyValue{legacy: kv, streams: js, owner: owner}
	opened.watch = &judgedWrites{KeyValue: watch, streams: js, newestMarker: opened.newestMarkerWithin}
	return opened, nil
}

func NewKeyValue(kv nats.KeyValue, watch jetstream.KeyValue, streams jetstream.JetStream) KeyValue {
	var owner *Client
	if streams != nil {
		owner = clientOwning(streams.Conn())
	}
	return KeyValue{legacy: kv, watch: watch, streams: streams, owner: owner}
}

func (kv KeyValue) Legacy() nats.KeyValue {
	return kv.legacy
}

func (kv KeyValue) Opened() bool {
	return kv.legacy != nil
}

func (kv KeyValue) CreateConfirmedByServer() bool {
	return kv.createConfirmed
}

func (kv KeyValue) WatchHandle() jetstream.KeyValue {
	return kv.watch
}

func (kv KeyValue) Streams() jetstream.JetStream {
	return kv.streams
}

func (kv KeyValue) Conn() *nats.Conn {
	if kv.streams == nil {
		return nil
	}
	return kv.streams.Conn()
}

func (kv KeyValue) Bucket() string {
	return kv.legacy.Bucket()
}

func (kv KeyValue) WatchKeys(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (*KeyWatcher, error) {
	if err := kv.watchCheck(keys); err != nil {
		return nil, err
	}
	watcher, err := kv.watchRefused(ctx, kv.watchCreate([]string{keys}), func(ctx context.Context) (jetstream.KeyWatcher, error) {
		return kv.watch.Watch(ctx, keys, opts...)
	})
	eventline.APIError("KeyValue.WatchKeys", "CONSUMER.CREATE", err)
	return watcher, kvAnswer(keys, err)
}

func (kv KeyValue) WatchFilteredKeys(ctx context.Context, keys []string, opts ...jetstream.WatchOpt) (*KeyWatcher, error) {
	for _, key := range keys {
		if err := kv.watchCheck(key); err != nil {
			return nil, err
		}
	}
	watcher, err := kv.watchRefused(ctx, kv.watchCreate(keys), func(ctx context.Context) (jetstream.KeyWatcher, error) {
		return kv.watch.WatchFiltered(ctx, keys, opts...)
	})
	eventline.APIError("KeyValue.WatchFilteredKeys", "CONSUMER.CREATE", err)
	return watcher, kvAnswer(keys, err)
}

func (kv KeyValue) watchWithin(ctx context.Context, create func(context.Context) (jetstream.KeyWatcher, error)) (jetstream.KeyWatcher, error) {
	wait := kv.owner.RequestWait()
	if wait <= 0 {
		wait = kv.defaultWait
	}
	if wait <= 0 {
		return create(ctx)
	}
	life, end := context.WithCancel(ctx)
	guard := kv.owner.ownClock().AfterFunc(wait, end)
	shown, _ := clock.WithShownDeadline(life)
	watcher, err := create(shown)
	answered := guard.Stop()
	if err == nil && (answered || ctx.Err() != nil) {
		return watcher, nil
	}
	end()
	switch {
	case err == nil:
		go kv.retireWatcher(watcher)
	case !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded):
		return nil, err
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case answered:
		return nil, err
	}
	return nil, fmt.Errorf("bus: the create of a watcher of KV bucket %s drew no answer within %s: %w", kv.Bucket(), wait, context.DeadlineExceeded)
}

func putOverhead(bucket string) int {
	return len("$KV..") + len(bucket)
}

func getOverhead(bucket string) int {
	return len("$JS.API.DIRECT.GET.KV_.") + len(bucket) + putOverhead(bucket)
}

func watchOverhead(bucket string) int {
	return len("$JS.API.CONSUMER.CREATE.KV_..00000000") + len(bucket) + putOverhead(bucket)
}

const (
	watchCreateBytes = 99_999
	widestSize       = 999_999_999
	kvHeaderBytes    = 200
)

func (kv KeyValue) check(key string, overhead, headerBytes, totalBytes int) error {
	prefix := ""
	if conn := kv.Conn(); conn != nil {
		prefix = conn.Opts.InboxPrefix
	}
	return keyWithin(key, protocolLineLimit(inboxPrefixBytes(prefix)+int(muxReply), headerBytes, totalBytes)-overhead)
}

func keyWithin(key string, limit int) error {
	if len(key) > limit {
		return fmt.Errorf("%w: a key of %d bytes, past %d", ErrTooLarge, len(key), limit)
	}
	if !validSubject(key) {
		return fmt.Errorf("%w: key %q", ErrInvalidSubject, key)
	}
	return nil
}

func (kv KeyValue) readCheck(key string) error {
	if kv.readsFromLeader() {
		return kv.leaderReadCheck(key)
	}
	return kv.check(key, getOverhead(kv.Bucket()), 0, 0)
}

func (kv KeyValue) leaderReadCheck(key string) error {
	return keyWithin(key, maxSubjectBytes-getOverhead(kv.Bucket()))
}

func (kv KeyValue) watchCheck(key string) error {
	return kv.check(key, watchOverhead(kv.Bucket()), 0, watchCreateBytes)
}

func (kv KeyValue) write(key string, valueBytes int) error {
	if err := keyWithin(key, maxSubjectBytes-watchOverhead(kv.Bucket())); err != nil {
		return err
	}
	return kv.check(key, putOverhead(kv.Bucket()), kvHeaderBytes, kvHeaderBytes+valueBytes)
}

func (kv KeyValue) createCheck(key string, valueBytes int) error {
	if err := kv.write(key, valueBytes); err != nil {
		return err
	}
	return kv.readCheck(key)
}

func (kv KeyValue) deleteCheck(key string) error {
	return kv.check(key, putOverhead(kv.Bucket()), kvHeaderBytes, kvHeaderBytes)
}

func invalidKey(key any, err error) error {
	if errors.Is(err, nats.ErrInvalidKey) || errors.Is(err, jetstream.ErrInvalidKey) {
		return fmt.Errorf("%w: key %q: %w", ErrInvalidKey, key, err)
	}
	return err
}

func kvAnswer(key any, err error) error {
	return Reconnecting(invalidKey(key, err))
}

const jsStreamMessageExceedsMaximum = 10054

func (kv KeyValue) MaxPayload() int {
	return int(kv.streams.Conn().MaxPayload())
}

func (kv KeyValue) tooLarge(key string, value int, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, nats.ErrMaxPayload) {
		var maxPayload int64
		if kv.owner == nil {
			maxPayload = int64(kv.MaxPayload())
		} else if maxPayload = kv.owner.maxPayload.Load(); maxPayload == 0 {
			return fmt.Errorf("%w: a value of %d bytes for key %q exceeds the server's max payload: %w", ErrTooLarge, value, key, err)
		}
		return fmt.Errorf("%w: a value of %d bytes for key %q against the server's max payload of %d bytes: %w", ErrTooLarge, value, key, maxPayload, err)
	}
	var apiErr *nats.APIError
	if !errors.As(err, &apiErr) || apiErr.ErrorCode != jsStreamMessageExceedsMaximum {
		return err
	}
	ctx, cancel := clock.WithShownTimeout(kv.owner.ownClock(), context.Background(), kv.owner.ownBucketReadTimeout())
	defer cancel()
	bucket := kv.Bucket()
	stream, streamErr := watchedOn(ctx, kv.owner, kv.Conn(), func() (jetstream.Stream, error) {
		return kv.streams.Stream(ctx, "KV_"+bucket)
	})
	eventline.APIError("KeyValue.tooLarge", "STREAM.INFO", streamErr)
	if streamErr != nil {
		return fmt.Errorf("%w: a value of %d bytes for key %q past the largest value of bucket %s: %w", ErrTooLarge, value, key, bucket, err)
	}
	return fmt.Errorf("%w: a value of %d bytes for key %q past the largest value of bucket %s, %d bytes with its headers: %w",
		ErrTooLarge, value, key, bucket, stream.CachedInfo().Config.MaxMsgSize, err)
}

// Get reads key's latest value from the bucket.
//
// The read is a direct get, as every read of this build's buckets is but an edge listener's, which
// is a get from the stream's leader (WithStreamMessageReads): nats.go sends a KV get
// to the stream's $JS.API.DIRECT.GET subject whenever that stream carries AllowDirect, and every
// bucket here carries it. A start creates its buckets with AllowDirect set, as nats.go's
// CreateKeyValue does (bucketStreamConfig), and nats.KeyValueConfig holds no field that unsets it;
// mapStreamToKVS, which both CreateKeyValue and KeyValue return a handle through, reads that
// stream's AllowDirect back as the handle's useDirect (readsDirect); and kvs.get passes
// nats.DirectGet to the GetLastMsg behind every read that flag is
// set on. Neither KV surface takes a per-read option for it: the legacy nats.KeyValue.Get takes a
// key alone and jetstream.KeyValue.Get a context and a key, and the jetstream side builds the
// same read (prepareKeyValueConfig sets AllowDirect, its own mapStreamToKVS sets useDirect, and
// stream.getMsg sends the direct get an AllowDirect stream asks for). So with ENVOY_NATS_REPLICAS
// above 1 a copy answers the read, one the queue group hands it at 90% caught up rather than when
// it is current (EnsureKeyValue above), and what it answers stands up to one write behind the
// bucket's leader. No test here reads a lagging copy: that takes a cluster, and these tests run
// one server.
//
// Get makes no read the stream's leader answers outside an edge listener, whose every read is one
// (WithStreamMessageReads). Reads the stream's leader answers stand beside it, each for a caller
// that decides a delete, a release or a write on what it reads. Each is js.GetLastMsg(stream,
// subject), or a get by sequence, without nats.DirectGet: a STREAM.MSG.GET, which the leader
// answers and natsgrant.KVWrite grants. The listener state bucket instead uses
// natsgrant.ListenerState, which grants direct gets for its machine's key families and no other
// read. What that read answers is a raw stream message rather than a KV entry, so a read of a
// key's newest message reads the KV-Operation header's DEL and PURGE itself (NewestFromLeader,
// kvOperation), and GetFromLeader answers a key whose newest message is a delete or a purge marker
// as nats.ErrKeyNotFound, as Get answers it. The repair of a session's consumer reads the session's
// record from the leader (session.SessionRegistry.RefreshFromLeader) and its interest row by a
// direct get (store.Registry.RefreshAt); cmd/listener's registeredTarget states what a copy behind
// costs that row's read.
func (kv KeyValue) Get(key string) (nats.KeyValueEntry, error) {
	if err := kv.readCheck(key); err != nil {
		return nil, err
	}
	if err := kv.guarded(key); err != nil {
		return nil, err
	}
	if kv.readsItsOwnDefinitely() {
		entry, err := refusedAfterOn(kv, kv.getSubjects(key), watched(kv, func() (nats.KeyValueEntry, error) { return kv.legacy.Get(key) }))
		return entry, kvAnswer(key, err)
	}
	entry, err := refusedReadOn(kv, kv.getSubjects(key), watched(kv, func() (nats.KeyValueEntry, error) { return kv.legacy.Get(key) }))
	entry, err = readDefinitely(context.Background(), kv, entry, err, func(ctx context.Context, nc *nats.Conn) (nats.KeyValueEntry, error) {
		return kv.readOn(ctx, nc, key, 0)
	})
	return entry, kvAnswer(key, err)
}

type LatestEntry struct {
	Entry    nats.KeyValueEntry
	Revision uint64
}

// GetLatest reads key's latest value as Get does. For a key whose newest message is a marker it
// answers nats.ErrKeyNotFound with the marker's revision. A direct get's answer holds the stored
// message's headers and after them the server's own, under the same names, and nats.go reads the
// first. So for a marker that the server copied from another key, Revision is the revision of that
// other marker, a write that expects it is refused, and GetLatestFromLeader reads the true one.
func (kv KeyValue) GetLatest(key string) (LatestEntry, error) {
	entry, err := kv.Get(key)
	eventline.APIError("KeyValue.GetLatest", "DIRECT.GET", err)
	if err == nil {
		return LatestEntry{Entry: entry, Revision: entry.Revision()}, nil
	}
	if !errors.Is(err, nats.ErrKeyNotFound) {
		return LatestEntry{}, err
	}
	revision, err := kv.newestMarker(key)
	if err != nil {
		return LatestEntry{}, err
	}
	return LatestEntry{Revision: revision}, nats.ErrKeyNotFound
}

func (kv KeyValue) newestMarker(key string) (uint64, error) {
	var (
		message *nats.RawStreamMsg
		err     error
	)
	if kv.owner != nil && kv.owner.streamMessageReads {
		message, err = leaderGet(kv.owner, context.Background(), kv.owner.jetStreamWait(), kv.Conn(), "KV_"+kv.Bucket(), func(ctx context.Context) (*nats.RawStreamMsg, error) {
			return kv.newestMessage(key, nats.Context(ctx))
		}, func(ctx context.Context, nc *nats.Conn) (*nats.RawStreamMsg, error) {
			return kv.newestMessageOn(nc, key, nats.Context(ctx))
		})
	} else {
		message, err = kv.newestMessage(key, nats.MaxWait(kv.owner.jetStreamWait()))
	}
	switch {
	case errors.Is(err, nats.ErrMsgNotFound):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("read the newest entry of key %s of KV bucket %s: %w", key, kv.Bucket(), err)
	case kvOperation(message.Header) != nats.KeyValuePut:
		return message.Sequence, nil
	}
	return 0, nil
}

// BoundedOn is Bounded for call, a call on kv - a read, a write or a delete of its bucket, or any
// run of them - that also ends when the connection kv's calls go out on is lost before call
// answers: nats.go reports it dropped, or it is replaced by another its client dialled, closed, or
// reconnected in place (connWatch). It then answers false with an error wrapping
// ErrRequestLostWithConnection rather than waiting out ctx. nats.go's KV calls wait on its
// shared response subscription until its own MaxWait and fail no request its connection drops
// (it fails only the pending flushes, and only ForceReconnect and a close clear the requests),
// and the server holds the old connection's subscriptions, the answer's route among them, until
// it reads that connection's close, so the caller cannot tell whether an answer will come; the
// caller sends it again on the connection once it is back. A ForceReconnect and a close of the
// connection clear the requests, and nats.go fails the waiting call itself, with
// nats.ErrDisconnected or nats.ErrConnectionClosed, before it reports the event: on a running
// client that call is lost with its connection too, and BoundedOn answers it so, unanswered,
// whichever of nats.go's answer and the watch's loss comes first (closedUnder). The close of a
// client that was stopped (Close, Drain; lostOrClosed) answers nats.ErrConnectionClosed, which
// callers read as lasting. A call of kv's own on a handle of a connection a running client has
// replaced, which no client watches (watchOwnedConnection), answers the loss itself (watchedOn); a
// call that reaches nats.go's handle some other way answers nats.go's own nats.ErrConnectionClosed,
// answered. An answer that is a loss already, of a call made inside call through one of these
// helpers or through a call of kv's own, which takes the same watch itself (watched), comes back as
// it is, unanswered: the inner loss is read as BoundedOn's own, and is not wrapped a second time.
//
// Everything else is Bounded's: call starts only once kv's connection can take it, waiting within
// ctx while nats.go reconnects it (awaitConnected), and a ctx that ends in that wait, or has ended
// once it is over, starts no call and answers false with Bounded's ErrReconnecting or ctx's error
// (endedUnsent). Once call has started, answered is false when ctx ended first, with ctx's error,
// unless call's answer is ready when ctx ends, which wins as it does in Bounded (boundedBeside),
// and the abandoned call runs on to its own end, so a write or a delete it sent may still land
// after the caller has answered, exactly as one whose ctx ended may. A call lost with its
// connection is not answered either, unless an answer of the call's own, and not nats.go's answer
// for the loss, is ready when the loss is seen: the server may have taken it before its answer was
// lost. A call answered nats.ErrConnectionClosed, a stopped client's or a replaced handle's, may
// have been taken by the server too. Two things differ. A ctx that can never end: Bounded runs
// call in the caller's goroutine then, with no wait for the connection, and BoundedOn waits for it
// from another, since the connection can still end the wait. And an answer that is ctx's end alone,
// once ctx has ended, is ctx's end rather than an answer (endedOnly): answered is false, with ctx's
// error, as when the wait saw ctx end first. A call handed ctx, such as a read from the stream's
// leader (ReadFromLeader, GetFromLeader), ends with that error at the moment ctx ends, so which of
// the two the wait sees first is chance, and its caller's refusal reads the same either way. An
// answer that carries another cause beside ctx's error, such as `bus: NATS is reconnecting:
// context deadline exceeded`, is answered as before. A call made under a context its caller marks
// as made under a lock (WithLockHeld), on a connection a client owns, waits for no connection:
// while that connection is down it starts nothing and answers false with the loss at once, unsent,
// naming that client, so the caller lets its lock go before it waits for the connection
// (awaitConnectedFor, Reconnected). Every loss it answers is marked as a handle's on kv's
// connection (onHandle), so Reconnected also waits for the reconnect hook that moves the caller's
// handle off a connection the client has replaced.
//
// The watch is the one of the client that owns the connection kv was opened on (watchConnection);
// a handle whose connection no client serves with - one a test opened on its own, or one its
// client has since replaced, which is closed, so nats.go fails a call on it at once - is waited
// for as Bounded waits. The watch is taken as BoundedOnConnection takes its own (boundedBeside),
// on a goroutine of its own beside call, which starts at once, so the wait ends at ctx's end
// whatever taking the watch costs: the owner's watch reads its connection's reconnect count, and
// the first watch of a connection registers its life's status listener, each of which waits for
// nats.go's connection lock, and nats.go holds that lock through a reconnect's dial and
// handshake. Two things keep a read off another client's held handshake, and either one is
// enough: the watch beside call, and finding the owner (clientOwning), which takes no client's
// lock and reads each live client's copy of its connection. Client.ResendRefusedCore, the send the
// listener's self-health probe makes of its role lane when it finds the lane inactive
// (cmd/listener's checkRoleLane), holds its client's lock while it reads the connection's status
// through nats.go's connection lock; Client.CoreSubOK, which /healthz asks of that lane, and the
// recovery's subscriptionsHealthy read that status with the lock released (connOpen). A lookup
// that took each live client's lock in turn, with the watch taken on the caller's goroutine, would
// keep call from starting until that client's held handshake ended, up to its connect timeout
// (connectTimeout, 5 s), past the caller's bound: the listener's role lane reads a claim within
// 2 s (TestAReadThroughBoundedOnWaitsForNoOtherClientsHeldHandshake). A drop after call sent its
// request is seen however late that watch is taken (boundedBeside).
func BoundedOn[T any](ctx context.Context, kv KeyValue, call func() (T, error)) (T, bool, error) {
	conn := kv.Conn()
	if conn == nil {
		return Bounded(ctx, nil, call)
	}
	if ctx.Done() != nil {
		var zero T
		if err := awaitConnectedFor(ctx, conn, kv.owner); err != nil {
			return zero, false, onHandle(err, conn)
		}
		if ctx.Err() != nil {
			return zero, false, endedUnsent(ctx, conn)
		}
	}
	value, answered, err := boundedBeside(ctx, func() *slog.Logger { return loggerOwning(conn) }, watchBefore(clientOwning(conn), conn), func() connWatch {
		watch, _ := watchOwnedConnection(conn)
		return watch
	}, call)
	return value, answered, onHandle(err, conn)
}

func awaitConnectedFor(ctx context.Context, conn *nats.Conn, opener *Client) error {
	if LockHeld(ctx) && conn != nil {
		if owner := clientOwning(conn); owner != nil {
			return closedIfStopped(owner.connForRequest(ctx))
		}
		reconnecting, answered := readHeldWithin(ctx, true, conn, func() bool { return connecting(conn) })
		if !answered {
			return opener.unreadBeforeSend(ctx, conn)
		}
		if reconnecting {
			return opener.lostOrClosed(nil, true)
		}
		return nil
	}
	return awaitConnected(ctx, conn)
}

// BoundedOnConnection is BoundedOn for a call on client's connection, the one client serves with
// as the call starts, from a caller that holds the client rather than a handle opened on that
// connection: a call that reaches its bucket through a handle it opens itself (roles.Buckets opens
// its handle inside the read it bounds), or any other JetStream call. A client with no connection
// is waited for as Bounded waits. A panic in call reaches the caller as one in Bounded's call
// does, its stack logged to client's logger.
//
// call starts only once client's connection can take it. A call made while nats.go reconnects that
// connection waits for it within ctx (Client.ensureConnWithContext), as BoundedOn's does, and a ctx
// that ends in that wait starts no call and answers false with `bus: NATS is reconnecting` and
// ctx's error. A call made on a closed connection starts once the client has replaced it with one
// dialled within ctx (connectWithContext), where BoundedOn's call starts at once and fails on its
// own (awaitConnected). A replacement that fails answers false with its own error: ctx's error when
// ctx ends during the dial (connectTrying), or the dial's error. On a stopped client whose
// connection is no longer live it answers false with errStopped and nats.ErrConnectionClosed
// (closedIfStopped). The wait reads the connection's state within ctx (readWithin), and that read
// waits for nats.go's connection lock, which nats.go holds through a reconnect's dial and
// handshake: a roles.Buckets read made during a held handshake begins no bucket's open and answers
// its caller at its own bound
// (TestABucketsReadMadeDuringAHeldHandshakeSendsNothingAndItsOpenHoldsNoLock). A ctx that can
// never end waits for no connection, as BoundedOn's does. On a client that answers a request made
// while its connection is down with the loss at once (withLossAtOnce), and under a context its
// caller marks as made under a lock (WithLockHeld), a call made then starts nothing and answers
// false with the loss, unsent, rather than wait (connForRequest). A connection that drops again
// after the wait refuses the call itself, which a KeyValue call names ErrReconnecting (kvAnswer).
//
// Once the call has started, as BoundedOn does, it reads no state of nats.go's on the caller's
// goroutine: the watch's reconnect count and its connection's life (watchConnection) and each read
// of whether the connection is lost at a connection event (connWatch.lostAtEvent) wait for
// nats.go's connection lock. So the watch is taken on a goroutine of its own beside call and read
// on another (connWatch.bound), and the wait ends at ctx's end however long nats.go holds that
// lock (boundedBeside).
func BoundedOnConnection[T any](ctx context.Context, client *Client, call func() (T, error)) (T, bool, error) {
	if ctx.Done() != nil && client.Connection() != nil {
		if err := client.connForRequest(ctx); err != nil {
			var zero T
			return zero, false, closedIfStopped(err)
		}
	}
	return boundedBeside(ctx, client.log, watchBefore(client, client.Connection()), func() connWatch {
		client.jetStreamWatchTakenForTest()
		return client.watchConnection()
	}, call)
}

func boundedBeside[T any](ctx context.Context, log func() *slog.Logger, first connWatch, watch func() connWatch, call func() (T, error)) (T, bool, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, false, err
	}
	watches := make(chan connWatch, 1)
	go func() { watches <- watch() }()
	pending := (<-chan connWatch)(watches)
	run := startBounded(call)
	var followed connWatch
	var lost <-chan struct{}
	stop := func() {}
	defer func() { stop() }()
	follow := func(w connWatch) {
		stop()
		var bounded context.Context
		bounded, stop = w.bound(ctx)
		followed, lost = w, bounded.Done()
	}
	if first.conn != nil {
		follow(first)
	}
	answered := func(got boundedAnswer[T]) (T, bool, error) {
		got.raise(log)
		if ended := ctx.Err(); ended != nil && endedOnly(got.err, ended) {
			return zero, false, ended
		}
		var inner *connectionLost
		if errors.As(got.err, &inner) {
			return zero, false, got.err
		}
		if pending != nil && ctx.Err() == nil && closeAnswer(got.err) {
			select {
			case taken := <-pending:
				followed, _ = followed.takenOver(taken)
			case <-followed.life:
			case <-ctx.Done():
			}
			pending = nil
		}
		if ctx.Err() == nil && followed.closedUnder(got.err) {
			if named := followed.client.lostOrClosed(got.err, false); !errors.Is(named, ErrRequestLostWithConnection) {
				return got.value, true, named
			}
			return zero, false, jetStreamCallLost(followed.client, got.err)
		}
		return got.value, true, got.err
	}
	for {
		select {
		case got := <-run.answers:
			return answered(got)
		case <-ctx.Done():
			if got, ok := run.ready(); ok {
				return answered(got)
			}
			return zero, false, run.leave(log, ctx.Err())
		case taken := <-pending:
			pending = nil
			if next, ok := followed.takenOver(taken); ok {
				follow(next)
			}
		case <-lost:
			if got, ok := run.ready(); ok {
				return answered(got)
			}
			err := ctx.Err()
			if err == nil {
				err = jetStreamCallLost(followed.client, nil)
			}
			return zero, false, run.leave(log, err)
		}
	}
}

func watchBefore(owner *Client, conn *nats.Conn) connWatch {
	if owner == nil {
		return connWatch{}
	}
	life := followedLife(conn)
	if life == nil {
		return connWatch{}
	}
	return connWatch{client: owner, conn: conn, life: life}
}

func (w connWatch) takenOver(taken connWatch) (connWatch, bool) {
	switch {
	case taken.conn == nil:
		return w, false
	case w.conn == nil:
		return taken, true
	case taken.conn != w.conn || !lifeCurrent(w.life):
		return w, false
	}
	taken.life = w.life
	return taken, true
}

var (
	wordsOnly = reflect.TypeOf(fmt.Errorf("%w", context.Canceled))
	markOnly  = reflect.TypeFor[noWord]()
)

func endedOnly(err, ended error) bool {
	for err != ended {
		if kind := reflect.TypeOf(err); kind != wordsOnly && kind != markOnly {
			return false
		}
		err = errors.Unwrap(err)
	}
	return true
}

func RequestOnConnection[T any](ctx context.Context, client *Client, request func(context.Context) (T, error)) (T, error) {
	for {
		if client.Connection() != nil {
			if err := client.connForRequest(ctx); err != nil {
				var zero T
				return zero, closedIfStopped(err)
			}
		}
		value, err := RequestOnConnectionWithoutWait(ctx, client, request)
		if !sentNothingWhileDown(ctx, err) || client.Connection() == nil {
			return value, err
		}
		openPublishIn(ctx).settle()
	}
}

// RequestOnConnectionWithoutWait makes one watched request without waiting for admission.
// A caller holding a lock sends nothing when the connection is down. A slow read keeps
// waiting within ctx while the connection's status record still reports it up. An answer of the
// server's that the request read before its connection was lost is the request's own, not the loss.
func RequestOnConnectionWithoutWait[T any](ctx context.Context, client *Client, request func(context.Context) (T, error)) (T, error) {
	var zero T
	client.jetStreamWatchTakenForTest()
	held := client.lockHeld(ctx)
	watch, err := client.watchConnectionWithin(ctx)
	if err != nil {
		return zero, namedJetStreamCall(err)
	}
	if watch.conn == nil {
		return request(ctx)
	}
	client.beforeRequestSendForTest()
	down, read := readHeldWithin(ctx, held, watch.conn, func() bool { return connecting(watch.conn) })
	if !read {
		return zero, namedJetStreamCall(client.unreadBeforeSend(ctx, watch.conn))
	}
	if down {
		if held {
			return zero, namedJetStreamCall(client.lostOrClosed(nil, true))
		}
		watch = connWatch{}
	}
	requestCtx, stopWatching := watch.bound(ctx)
	defer stopWatching()
	requestCtx = context.WithValue(requestCtx, watchedRequestKey{}, true)
	reading := &definiteInbox{began: make(chan struct{})}
	requestCtx = context.WithValue(requestCtx, definiteInboxKey{}, reading)
	type answer struct {
		value T
		err   error
	}
	answers := make(chan answer, 1)
	go func() {
		value, err := request(requestCtx)
		answers <- answer{value: value, err: err}
	}()
	answered := func(got answer) (T, error) {
		if sentNothingWhileDown(ctx, got.err) || serverAnswered(got.err) && !noResponder(got.err) {
			return got.value, got.err
		}
		named, ok := watch.lossOf(ctx, requestCtx, got.err)
		if !ok {
			return got.value, got.err
		}
		if !errors.Is(named, ErrRequestLostWithConnection) {
			return zero, named
		}
		return zero, fmt.Errorf("bus: a JetStream call: %w", named)
	}
	select {
	case got := <-answers:
		return answered(got)
	case <-requestCtx.Done():
	}
	if got, ok := afterItsRead(answers, reading); ok {
		return answered(got)
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	return zero, jetStreamCallLost(client, nil)
}

func jetStreamCallLost(c *Client, cause error) error {
	return namedJetStreamCall(c.lostOrClosed(cause, false))
}

func namedJetStreamCall(err error) error {
	if !errors.Is(err, ErrRequestLostWithConnection) {
		return err
	}
	return fmt.Errorf("bus: a JetStream call: %w", err)
}

func watchOwnedConnection(conn *nats.Conn) (connWatch, bool) {
	owner := clientOwning(conn)
	if owner == nil {
		return connWatch{}, false
	}
	owner.jetStreamWatchTakenForTest()
	watch := owner.watchConnection()
	if watch.conn != conn {
		return connWatch{}, false
	}
	return watch, true
}

func watchedOn[T any](ctx context.Context, owner *Client, conn *nats.Conn, call func() (T, error)) (T, error) {
	if owner == nil || alreadyWatched(ctx) || ctx.Err() != nil {
		value, err := call()
		return value, reconnectingOn(conn, err)
	}
	current := clientOwning(conn)
	value, err := watchedBy(namedRequests{conn: conn}, ctx, current, call)
	if closeAnswer(err) && (current != owner || clientOwning(conn) != owner) {
		err = owner.lostIfClosed(err, conn, current != owner)
	}
	return value, reconnectingOn(conn, onHandle(err, conn))
}

func watched[T any](kv KeyValue, call func() (T, error)) func() (T, error) {
	return func() (T, error) { return watchedOn(context.Background(), kv.owner, kv.Conn(), call) }
}

func guardedWrite[T any](ctx context.Context, kv KeyValue, key string, send func() (T, error)) func() (T, error) {
	return func() (T, error) {
		return watchedOn(ctx, kv.owner, kv.Conn(), func() (T, error) {
			if err := kv.guarded(key); err != nil {
				var none T
				return none, err
			}
			return send()
		})
	}
}

func (kv KeyValue) RefusesRead(key string) error {
	return refusedKey(key, kv.readCheck(key))
}

func refusedKey(key string, bound error) error {
	if bound != nil {
		return bound
	}
	if !natsKeyValid(key) {
		return invalidKey(key, nats.ErrInvalidKey)
	}
	return nil
}

func (kv KeyValue) RefusesWrite(key string) error {
	return refusedKey(key, kv.write(key, widestSize))
}

func natsKeyValid(key string) bool {
	if key == "" || key[0] == '.' || key[len(key)-1] == '.' {
		return false
	}
	for i := range len(key) {
		switch c := key[i]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '-', c == '/', c == '_', c == '=', c == '.':
		default:
			return false
		}
	}
	return true
}

func (kv KeyValue) GetRevision(key string, revision uint64) (nats.KeyValueEntry, error) {
	read := func() (nats.KeyValueEntry, error) { return kv.legacy.GetRevision(key, revision) }
	if kv.readsItsOwnDefinitely() {
		entry, err := refusedAfterOn(kv, kv.revisionSubjects, watched(kv, read))
		return entry, kvAnswer(key, err)
	}
	entry, err := refusedReadOn(kv, kv.revisionSubjects, watched(kv, read))
	entry, err = readDefinitely(context.Background(), kv, entry, err, func(ctx context.Context, nc *nats.Conn) (nats.KeyValueEntry, error) {
		return kv.readOn(ctx, nc, key, revision)
	})
	return entry, kvAnswer(key, err)
}

func (kv KeyValue) Put(key string, value []byte) (uint64, error) {
	if err := kv.write(key, len(value)); err != nil {
		return 0, err
	}
	revision, err := writtenOn(kv, key, guardedWrite(context.Background(), kv, key, func() (uint64, error) { return kv.legacy.Put(key, value) }))
	return revision, kv.tooLarge(key, len(value), kvAnswer(key, err))
}

func (kv KeyValue) PutString(key string, value string) (uint64, error) {
	if err := kv.write(key, len(value)); err != nil {
		return 0, err
	}
	revision, err := writtenOn(kv, key, guardedWrite(context.Background(), kv, key, func() (uint64, error) { return kv.legacy.PutString(key, value) }))
	return revision, kv.tooLarge(key, len(value), kvAnswer(key, err))
}

func (kv KeyValue) Create(key string, value []byte) (uint64, error) {
	if err := kv.createCheck(key, len(value)); err != nil {
		return 0, err
	}
	create := func() (uint64, error) { return kv.legacy.Create(key, value) }
	if kv.sends != nil {
		create = func() (uint64, error) { return kv.legacyCreateOverMarker(key, value) }
	}
	revision, err := writtenOn(kv, key, guardedWrite(context.Background(), kv, key, create))
	return revision, kv.tooLarge(key, len(value), kvAnswer(key, err))
}

func (kv KeyValue) legacyCreateOverMarker(key string, value []byte) (uint64, error) {
	revision, err := kv.legacy.Update(key, value, 0)
	if err == nil {
		return revision, nil
	}
	if marker, readErr := kv.newestMarker(key); readErr == nil && marker > 0 {
		kv.countSend(key)
		return kv.legacy.Update(key, value, marker)
	}
	return 0, existsOnMismatch(err)
}

func (kv KeyValue) Update(key string, value []byte, last uint64) (uint64, error) {
	if err := kv.write(key, len(value)); err != nil {
		return 0, err
	}
	revision, err := writtenOn(kv, key, guardedWrite(context.Background(), kv, key, func() (uint64, error) { return kv.legacy.Update(key, value, last) }))
	return revision, kv.tooLarge(key, len(value), kvAnswer(key, existsOnMismatch(err)))
}

func existsOnMismatch(err error) error {
	if errors.Is(err, nats.ErrKeyRevisionMismatch) && !errors.Is(err, nats.ErrKeyExists) {
		return fmt.Errorf("%w: %w", err, nats.ErrKeyExists)
	}
	return err
}

func (kv KeyValue) GetWithin(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	if kv.readsFromLeader() {
		return kv.GetFromLeader(ctx, key)
	}
	if err := kv.readCheck(key); err != nil {
		return nil, err
	}
	entry, err := refusedReadOn(kv, kv.getSubjects(key), func() (jetstream.KeyValueEntry, error) {
		return watchedOn(ctx, kv.owner, kv.Conn(), func() (jetstream.KeyValueEntry, error) { return kv.watch.Get(ctx, key) })
	})
	if err == nil {
		return jetstreamEntry{entry}, nil
	}
	read, err := readDefinitely(ctx, kv, nil, legacyAnswer(err), func(ctx context.Context, nc *nats.Conn) (nats.KeyValueEntry, error) {
		return kv.readOn(ctx, nc, key, 0)
	})
	if err != nil {
		return nil, kvAnswer(key, err)
	}
	return read, nil
}

func (kv KeyValue) CreateWithin(ctx context.Context, key string, value []byte) (uint64, error) {
	if err := kv.createCheck(key, len(value)); err != nil {
		return 0, err
	}
	create := func(sends context.Context) (uint64, error) {
		return guardedWrite(sends, kv, key, func() (uint64, error) { return kv.watch.Create(sends, key, value) })()
	}
	if kv.readsFromLeader() || kv.sends != nil {
		create = func(sends context.Context) (uint64, error) { return kv.createOverMarker(sends, key, value) }
	}
	revision, err := writtenWithin(kv, ctx, key, create)
	return revision, kv.tooLarge(key, len(value), kvAnswer(key, legacyAnswer(err)))
}

func (kv KeyValue) createOverMarker(ctx context.Context, key string, value []byte) (uint64, error) {
	update := func(last uint64) (uint64, error) {
		return guardedWrite(ctx, kv, key, func() (uint64, error) { return kv.watch.Update(ctx, key, value, last) })()
	}
	return createOverMarker(update, func() (uint64, error) {
		marker, err := kv.newestMarkerWithin(ctx, key)
		if err == nil && marker > 0 && ctx.Err() == nil {
			kv.countSend(key)
		}
		return marker, err
	})
}

func (kv KeyValue) newestMarkerWithin(ctx context.Context, key string) (uint64, error) {
	if kv.readsFromLeader() {
		newest, err := kv.NewestFromLeader(ctx, key)
		if err != nil || newest.Operation() == nats.KeyValuePut {
			return 0, err
		}
		return newest.Revision(), nil
	}
	message, err := kv.newestMessage(key, nats.Context(ctx))
	if err != nil || kvOperation(message.Header) == nats.KeyValuePut {
		return 0, err
	}
	return message.Sequence, nil
}

func (kv KeyValue) UpdateWithin(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	if err := kv.write(key, len(value)); err != nil {
		return 0, err
	}
	revision, err := writtenWithin(kv, ctx, key, func(sends context.Context) (uint64, error) {
		return guardedWrite(sends, kv, key, func() (uint64, error) {
			return admittedWrite(sends, func() (uint64, error) { return kv.watch.Update(sends, key, value, last) })
		})()
	})
	return revision, kv.tooLarge(key, len(value), kvAnswer(key, existsOnMismatch(legacyAnswer(err))))
}

func (kv KeyValue) PutWithin(ctx context.Context, key string, value []byte) (uint64, error) {
	if err := kv.write(key, len(value)); err != nil {
		return 0, err
	}
	revision, err := writtenWithin(kv, ctx, key, func(sends context.Context) (uint64, error) {
		return guardedWrite(sends, kv, key, func() (uint64, error) { return kv.watch.Put(sends, key, value) })()
	})
	return revision, kv.tooLarge(key, len(value), kvAnswer(key, legacyAnswer(err)))
}

func (kv KeyValue) readsFromLeader() bool {
	stated, ok := kv.legacy.(statedReads)
	return ok && !stated.readsDirectly()
}

type jetstreamEntry struct{ jetstream.KeyValueEntry }

var _ nats.KeyValueEntry = jetstreamEntry{}

func (e jetstreamEntry) Operation() nats.KeyValueOp {
	return nats.KeyValueOp(e.KeyValueEntry.Operation())
}

var legacyAnswers = [...]struct{ jetstream, legacy error }{
	{jetstream.ErrKeyNotFound, nats.ErrKeyNotFound},
	{jetstream.ErrKeyExists, nats.ErrKeyExists},
	{jetstream.ErrKeyRevisionMismatch, nats.ErrKeyRevisionMismatch},
}

func legacyAnswer(err error) error {
	if err == nil {
		return nil
	}
	errs := []error{err}
	if apiErr, ok := errors.AsType[*jetstream.APIError](err); ok {
		errs = append(errs, &nats.APIError{Code: apiErr.Code, ErrorCode: nats.ErrorCode(apiErr.ErrorCode), Description: apiErr.Description})
	}
	for _, known := range legacyAnswers {
		if errors.Is(err, known.jetstream) {
			errs = append(errs, known.legacy)
		}
	}
	if len(errs) == 1 {
		return err
	}
	return legacyNamed{errs: errs}
}

type legacyNamed struct{ errs []error }

func (e legacyNamed) Error() string   { return e.errs[0].Error() }
func (e legacyNamed) Unwrap() []error { return e.errs }

func IsCASConflict(err error) bool {
	return errors.Is(err, nats.ErrKeyExists) || errors.Is(err, nats.ErrKeyRevisionMismatch) || errors.Is(err, wrongLastSequenceReplicated)
}

var wrongLastSequenceReplicated = &nats.APIError{Code: 400, ErrorCode: nats.JSErrCodeStreamWrongLastSequenceConstant}

func mapKVRevisionMismatch(err error) error {
	if isWrongLastSequence(err) {
		return fmt.Errorf("%w: %w", err, nats.ErrKeyRevisionMismatch)
	}
	return err
}

func isWrongLastSequence(err error) bool {
	var legacy *nats.APIError
	if errors.As(err, &legacy) {
		return legacy.ErrorCode == nats.JSErrCodeStreamWrongLastSequence || legacy.ErrorCode == nats.JSErrCodeStreamWrongLastSequenceConstant
	}
	var current *jetstream.APIError
	return errors.As(err, &current) &&
		(current.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence || current.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant)
}

// WrongLastSequenceAtZero reports whether err is JetStream's 10071 refusal naming last sequence 0,
// "wrong last sequence: 0". Another writer's message on the subject is named by its own sequence,
// above 0, so a refusal at 0 is no conflict: the leader's read of the subject's last sequence
// failed and answered "not found" (nats-server v2.15.4 fileStore.LoadLastSeq,
// nats-io/nats-server#9072), or the delete marker a write was made at expired before it landed.
func WrongLastSequenceAtZero(err error) bool {
	var legacy *nats.APIError
	if errors.As(err, &legacy) && legacy.ErrorCode == nats.JSErrCodeStreamWrongLastSequence {
		return legacy.Description == wrongLastSequenceZero
	}
	var current *jetstream.APIError
	return errors.As(err, &current) && current.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence &&
		current.Description == wrongLastSequenceZero
}

const wrongLastSequenceZero = "wrong last sequence: 0"

// NamedLastSequence is the sequence of the subject's newest message that err, a write's refusal, names, or
// 0 where it names none. A server that cannot open the storage block of that message names it only while
// the block's list of subjects is still in its memory. Without the list, nats-server answers as for an
// empty subject: it takes a write that expects one (nats-io/nats-server#9072), or refuses it at 0
// (WrongLastSequenceAtZero).
func NamedLastSequence(err error) (named uint64) {
	refused, ok := errors.AsType[*nats.APIError](err)
	if !ok || refused.ErrorCode != nats.JSErrCodeStreamWrongLastSequence {
		return 0
	}
	if sequence, ok := strings.CutPrefix(refused.Description, "wrong last sequence: "); ok {
		named, _ = strconv.ParseUint(sequence, 10, 64)
	}
	return named
}

// ExpectedEmptyRefusal is err for a write that expected stream's subject empty, with the refusal
// WrongLastSequenceAtZero reads answered as ErrUnreadableSubject: never IsCASConflict, so no writer
// takes it as another writer's win or as its own write already done, and every writer answers it
// unavailable. It counts nothing in envoy_unreadable_subject_total, which only the guard's reads
// confirm (CreateIfAbsent). Any other err is returned as it is.
func ExpectedEmptyRefusal(stream, subject string, err error) error {
	if !WrongLastSequenceAtZero(err) {
		return err
	}
	return fmt.Errorf("%w (the stream answered %q)", &UnreadableSubjectError{Stream: stream, Subject: subject}, err.Error())
}

// ExpectedEmptyRefusal maps a refusal of this bucket's key as ExpectedEmptyRefusal does for a
// stream subject.
func (kv KeyValue) ExpectedEmptyRefusal(key string, err error) error {
	return ExpectedEmptyRefusal("KV_"+kv.Bucket(), subjectsPrefix(kv.Bucket())+key, err)
}

type HeaderDeletes interface {
	DeleteWithHeader(ctx context.Context, key string, revision uint64, header nats.Header) error
}

func (kv KeyValue) DeleteWithHeader(ctx context.Context, key string, revision uint64, header nats.Header) error {
	if err := kv.deleteCheck(key); err != nil {
		return err
	}
	if !natsKeyValid(key) {
		return kvAnswer(key, nats.ErrInvalidKey)
	}
	if deletes, ok := kv.legacy.(HeaderDeletes); ok {
		_, err := guardedWrite(ctx, kv, key, func() (struct{}, error) { return struct{}{}, deletes.DeleteWithHeader(ctx, key, revision, header) })()
		return err
	}
	msg := nats.NewMsg("$KV." + kv.Bucket() + "." + key)
	for k, vals := range header {
		msg.Header[k] = slices.Clone(vals)
	}
	msg.Header.Set(kvOperationHeader, kvDeleteMarker)
	msg.Header.Set(nats.ExpectedLastSubjSeqHdr, strconv.FormatUint(revision, 10))
	_, err := writtenWithin(kv, ctx, key, func(sends context.Context) (struct{}, error) {
		return guardedWrite(sends, kv, key, func() (struct{}, error) {
			ack, err := kv.streams.PublishMsg(sends, msg)
			if err == nil {
				err = RefuseCrossedAck(ack, "KV_"+kv.Bucket(), revision)
			}
			return struct{}{}, err
		})()
	})
	return kvAnswer(key, mapKVRevisionMismatch(legacyAnswer(err)))
}
func (kv KeyValue) Delete(key string, opts ...nats.DeleteOpt) error {
	if err := kv.deleteCheck(key); err != nil {
		return err
	}
	_, err := writtenOn(kv, key, guardedWrite(context.Background(), kv, key, func() (struct{}, error) { return struct{}{}, kv.legacy.Delete(key, opts...) }))
	return kvAnswer(key, err)
}

func (kv KeyValue) DeleteWithin(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	if err := kv.deleteCheck(key); err != nil {
		return err
	}
	_, err := writtenWithin(kv, ctx, key, func(sends context.Context) (struct{}, error) {
		return guardedWrite(sends, kv, key, func() (struct{}, error) { return struct{}{}, kv.watch.Delete(sends, key, opts...) })()
	})
	return kvAnswer(key, legacyAnswer(err))
}

func (kv KeyValue) ReadStored(ctx context.Context, key string, readable func(value []byte) bool) (nats.KeyValueEntry, error) {
	entry, err := kv.Get(key)
	eventline.APIError("KeyValue.ReadStored", "DIRECT.GET", err)
	if err != nil || readable == nil || readable(entry.Value()) {
		return entry, err
	}
	return kv.GetFromLeader(ctx, key)
}

type Sent interface {
	Inc(labels ...[2]string)
}

func (kv KeyValue) CountingSends(sent Sent) KeyValue {
	kv.sends = sent
	return kv
}

func (kv KeyValue) DeleteAtRead(ctx context.Context, key string) (LeaderEntry, error) {
	leader, err := kv.ReadFromLeader(ctx, key)
	switch {
	case errors.Is(err, ErrRefused):
		return LeaderEntry{}, kv.DeleteWithin(ctx, key)
	case err != nil:
		return LeaderEntry{}, err
	case leader.Kind == LeaderAbsent || leader.Kind == LeaderMarker:
		return LeaderEntry{}, nil
	}
	revision, err := kv.DeleteAt(ctx, key, leader.Revision)
	if revision != leader.Revision {
		leader = LeaderEntry{Kind: LeaderServerWritten, Revision: revision}
	}
	return leader, err
}

func (kv KeyValue) DeleteAt(ctx context.Context, key string, revision uint64) (uint64, error) {
	err := kv.DeleteWithin(ctx, key, jetstream.LastRevision(revision))
	if err == nil || !IsCASConflict(err) {
		return revision, err
	}
	leader, readErr := kv.ReadFromLeader(ctx, key)
	if readErr != nil {
		return revision, readErr
	}
	if leader.WrittenByServer() {
		return leader.Revision, kv.DeleteWithin(ctx, key, jetstream.LastRevision(leader.Revision))
	}
	return revision, err
}

func (kv KeyValue) Purge(key string, opts ...nats.DeleteOpt) error {
	if err := kv.deleteCheck(key); err != nil {
		return err
	}
	_, err := writtenOn(kv, key, guardedWrite(context.Background(), kv, key, func() (struct{}, error) { return struct{}{}, kv.legacy.Purge(key, opts...) }))
	return kvAnswer(key, err)
}

func (kv KeyValue) Status() (nats.KeyValueStatus, error) {
	status, err := refusedOn(kv, []string{jsAPI("STREAM.INFO", "KV_"+kv.Bucket())}, watched(kv, kv.legacy.Status))
	return readDefinitely(context.Background(), kv, status, err, func(ctx context.Context, nc *nats.Conn) (nats.KeyValueStatus, error) {
		js, err := JetStreamOn(nc)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", errNoDefiniteAnswer, err)
		}
		info, err := js.StreamInfo("KV_"+kv.Bucket(), nats.Context(ctx))
		if err != nil {
			return nil, err
		}
		return bucketStatus{bucket: kv.Bucket(), info: info}, nil
	})
}

// Bounded is call, a bucket call on conn that takes no context, as a caller holding ctx waits for
// it: nats.go's KV reads, writes and deletes take none and wait out the JetStream MaxWait (10 s), so
// the wait ends at the earlier of call's answer and ctx's end. conn is the connection the bucket's
// handle is on (KeyValue.Conn), and nil waits for none.
//
// call starts only once conn can take it. While nats.go reconnects conn, which with the reconnect
// buffer off refuses every send at once, a caller holding a lock returns an unsent loss.
// Others wait within ctx (awaitConnectedFor). If ctx ends there, answered is false and err is
// ErrReconnecting with ctx's error, `bus: NATS is reconnecting: context deadline exceeded`, so the
// caller's answer says why the bus did not answer. ctx is read again once the wait ends, before
// the call starts, so a call never starts after its caller's ctx has ended. A ctx found ended
// there starts no call either, and its err is the same ErrReconnecting while nats.go reconnects
// conn, and ctx's bare error while nats.go is not connecting or reconnecting conn (endedUnsent). A
// connection that drops again after the wait refuses the call itself, which a KeyValue call names
// ErrReconnecting (kvAnswer).
//
// The wait and endedUnsent read conn's state, and each read waits for nats.go's connection lock,
// which nats.go holds through a reconnect's dial and handshake. So each read is made on a goroutine
// of its own and waited for within ctx (readWithin). A call made during a handshake waits for the
// connection as a call made between two attempts does: when ctx ends first, it starts no call, and
// its err is the same ErrReconnecting, at ctx's end. Each read is given ConnLockWait however soon
// ctx ends, so a connection whose lock is free gives the answers above under any ctx, and a call
// made during a handshake under a ctx that ends sooner answers once ConnLockWait has passed. A read
// left running when Bounded returns ends when nats.go lets the lock go, and changes nothing.
//
// A start's waits on the cluster pass a nil conn (sentAgain, limitedRead, updateStream and the
// stream ensure's migrate and purge): their requests go through a JetStream context that names a
// send nats.go refuses while it reconnects (namedRequests), so such a send fails at once as
// ErrReconnecting. A first send so refused is the step's answer, as any answer that is not a
// silence (unanswered) is; a send again so refused waits for the reconnect and is sent once more
// (sentAgain). A call that waits for its client's connection itself passes a nil conn too: a send
// window's first pin (window.pinFirst). So does a call that reads its connection's state itself, an
// intake's flush of its hand-backs (delivery's flushHandBacks) and a relay's read of the replies
// its connection was delivered (SessionConsumers.ReadDelivered). A read of roles.Buckets is not a
// Bounded call: it is bounded on its client's connection (BoundedOnConnection), which waits for
// that client's connection before it starts the read. The listener's flush that /healthz and
// /readyz share passes a nil conn too (cmd/listener busAnswers): a flush takes nats.go's
// connection lock before it waits on its context, and again to forget its PING once that context
// ends, so a reconnect's handshake would otherwise hold the check past its budget. A call on a bucket
// handle that must also end at its connection's loss is BoundedOn, which waits for the connection
// as this does before it starts the call.
// A legacy JetStream read (namedRead) passes a nil conn too: nats.go takes its connection lock to
// remove the request's reply entry when ctx ends.
//
// Once call has started, answered is false when ctx ended first, and err is then ctx's error; the
// abandoned call runs on to its own end and its answer is dropped. So a write or a delete that was
// sent may still land after the caller has answered (each caller says why that is safe), and one
// still waiting for the connection when ctx ended was never sent and never lands. A ctx that can
// never end (context.Background, which a caller with no request behind it passes) is simply call,
// in this goroutine, with no wait: there is no deadline to wait within, so a call on a
// reconnecting connection fails at once as ErrReconnecting. A background loop is not such a
// caller: the role claim reaper passes its own loop's ctx, which the listener's shutdown ends
// under a pass in flight or a wait (store.StartRoleClaimReaper).
// An answer ready when ctx ends wins over ctx's error.
//
// A panic in call while the wait runs reaches the caller as a panic of its own, with the value
// call panicked with, so a caller that recovers panics recovers it: the wait logs the stack of
// call's goroutine once at ERROR, to the logger of the client that owns conn (loggerOwning), since
// the caller's own trace does not show it, then panics again (startBounded). A panic once the wait
// has ended without call's answer has no caller left to reach and ends the process from call's
// goroutine. Under a ctx that can never end, call's panic is already the caller's.
func Bounded[T any](ctx context.Context, conn *nats.Conn, call func() (T, error)) (value T, answered bool, err error) {
	return boundedReading(ctx, conn, nil, call)
}

func boundedReading[T any](ctx context.Context, conn *nats.Conn, reading *definiteInbox, call func() (T, error)) (value T, answered bool, err error) {
	if ctx.Done() == nil {
		value, err = call()
		return value, true, err
	}
	if err := awaitConnectedFor(ctx, conn, nil); err != nil {
		return value, false, err
	}
	if ctx.Err() != nil {
		return value, false, endedUnsent(ctx, conn)
	}
	log := func() *slog.Logger { return loggerOwning(conn) }
	run := startBounded(call)
	select {
	case got := <-run.answers:
		got.raise(log)
		return got.value, true, got.err
	case <-ctx.Done():
		if got, ok := run.after(reading); ok {
			got.raise(log)
			return got.value, true, got.err
		}
		return value, false, run.leave(log, ctx.Err())
	}
}

type boundedRun[T any] struct {
	answers chan boundedAnswer[T]
	mu      sync.Mutex
	left    bool
}

type boundedAnswer[T any] struct {
	value    T
	err      error
	panicked any
	stack    []byte
}

func startBounded[T any](call func() (T, error)) *boundedRun[T] {
	run := &boundedRun[T]{answers: make(chan boundedAnswer[T], 1)}
	go func() {
		defer func() {
			panicked := recover()
			if panicked == nil {
				return
			}
			stack := debug.Stack()
			run.mu.Lock()
			gone := run.left
			if !gone {
				run.answers <- boundedAnswer[T]{panicked: panicked, stack: stack}
			}
			run.mu.Unlock()
			if gone {
				panic(panicked)
			}
		}()
		value, err := call()
		run.answers <- boundedAnswer[T]{value: value, err: err}
	}()
	return run
}

func (run *boundedRun[T]) ready() (boundedAnswer[T], bool) {
	select {
	case got := <-run.answers:
		return got, true
	default:
		return boundedAnswer[T]{}, false
	}
}

func (run *boundedRun[T]) after(reading *definiteInbox) (boundedAnswer[T], bool) {
	if reading == nil {
		return run.ready()
	}
	return afterItsRead(run.answers, reading)
}

func (run *boundedRun[T]) leave(log func() *slog.Logger, err error) error {
	run.mu.Lock()
	run.left = true
	run.mu.Unlock()
	if got, ok := run.ready(); ok {
		got.raise(log)
	}
	return err
}

func (got boundedAnswer[T]) raise(log func() *slog.Logger) {
	if got.panicked == nil {
		return
	}
	log().Error("envoy nats a bounded call panicked",
		slog.String("panic", fmt.Sprint(got.panicked)),
		slog.String("stack", string(got.stack)))
	panic(got.panicked)
}

type StreamState struct {
	Name             string
	FirstSeq         uint64
	LastSeq          uint64
	Msgs             uint64
	LastTime         time.Time
	Created          time.Time
	MaxAge           time.Duration
	FromLeader       bool
	OneMessagePerKey bool
}

func (s StreamState) Unchanged(other StreamState) bool {
	return s.Created.Equal(other.Created) && s.FirstSeq == other.FirstSeq &&
		s.LastSeq == other.LastSeq && s.Msgs == other.Msgs && s.LastTime.Equal(other.LastTime)
}

func (kv KeyValue) ReadStreamState(ctx context.Context) (StreamState, error) {
	ctx, cancel := clock.WithShownTimeout(kv.owner.ownClock(), ctx, kv.owner.ownBucketReadTimeout())
	defer cancel()
	stream, err := refusedOn(kv, []string{jsAPI("STREAM.INFO", "KV_"+kv.Bucket())}, watched(kv, func() (jetstream.Stream, error) {
		return AskTwice(func() (jetstream.Stream, error) {
			stream, err := kv.streams.Stream(ctx, "KV_"+kv.Bucket())
			if err != nil {
				return nil, err
			}
			return stream, RefuseCrossed("KV_"+kv.Bucket(), stream.CachedInfo().Config.Name)
		})
	}))
	stream, err = readDefinitely(ctx, kv, stream, err, func(ctx context.Context, nc *nats.Conn) (jetstream.Stream, error) {
		js, err := jetstream.New(nc, kv.owner.jetStreamOptions()...)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", errNoDefiniteAnswer, err)
		}
		return js.Stream(ctx, "KV_"+kv.Bucket())
	})
	if errors.Is(err, jetstream.ErrStreamNotFound) {
		answer, name := fmt.Errorf("%w: %w", nats.ErrStreamNotFound, err), "KV_"+kv.Bucket()
		if own, operatorMade := operatorMadeOn(kv.Conn()); operatorMade && MissingStoreRepair(name) != RepairBucketsCreate {
			return StreamState{}, MissingStore(name, true, own.holds(name), answer)
		}
		return StreamState{}, fmt.Errorf("read the stream of KV bucket %s: %w", kv.Bucket(), answer)
	}
	if err != nil {
		return StreamState{}, err
	}
	info := stream.CachedInfo()
	return StreamState{
		Name:       info.Config.Name,
		FirstSeq:   info.State.FirstSeq,
		LastSeq:    info.State.LastSeq,
		Msgs:       info.State.Msgs,
		LastTime:   info.State.LastTime,
		Created:    info.Created,
		MaxAge:     info.Config.MaxAge,
		FromLeader: answeredByLeader(info.Cluster, info.Config.Replicas) == nil,
		OneMessagePerKey: info.State.Msgs == info.State.NumSubjects && info.Config.MaxMsgsPerSubject == 1 &&
			len(info.Config.Subjects) == 1 && info.Config.Subjects[0] == subjectsPrefix(kv.Bucket())+">" &&
			info.Config.Mirror == nil && len(info.Config.Sources) == 0 && info.Config.SubjectTransform == nil,
	}, nil
}

// ErrNotFromLeader is wrapped by the error of a read that takes only the answer of the stream's
// leader, where the copy that answered names no leader, names another peer, or is a member of several
// copies that names itself and has no term as their leader yet.
var ErrNotFromLeader = errors.New("the copy that answered is not the stream's leader")

// AnsweredByLeader returns nil where cluster, from an answer about a stream of that many copies, says
// that the stream's leader gave the answer, and otherwise an error that wraps ErrNotFromLeader.
func AnsweredByLeader(cluster *jetstream.ClusterInfo, copies int) error {
	return answeredByLeader(cluster, copies)
}

func answeredByLeader(cluster *jetstream.ClusterInfo, copies int) error {
	if cluster == nil || cluster.Leader == "" {
		return fmt.Errorf("%w: it names no leader", ErrNotFromLeader)
	}
	for _, peer := range cluster.Replicas {
		if peer != nil && peer.Name == cluster.Leader {
			return fmt.Errorf("%w: it names %s, another peer", ErrNotFromLeader, peer.Name)
		}
	}
	if copies > 1 && cluster.LeaderSince == nil {
		return fmt.Errorf("%w: it names %s, which has no term as the leader yet", ErrNotFromLeader, cluster.Leader)
	}
	return nil
}

func (kv KeyValue) ReadHistory(ctx context.Context, key string) ([]jetstream.KeyValueEntry, error) {
	var entries []jetstream.KeyValueEntry
	complete, err := kv.firstDelivery(ctx, key, func(entry jetstream.KeyValueEntry) {
		entries = append(entries, entry)
	}, jetstream.IncludeHistory())
	if err != nil {
		return nil, err
	}
	if !complete {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("read the history of key %s of KV bucket %s: %w", key, kv.Bucket(), err)
		}
		return nil, fmt.Errorf("read the history of key %s of KV bucket %s: the watch ended after %d revisions, before it had delivered them all", key, kv.Bucket(), len(entries))
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("read the history of key %s: %w", key, nats.ErrKeyNotFound)
	}
	return entries, nil
}

func (kv KeyValue) firstDelivery(ctx context.Context, keys string, take func(jetstream.KeyValueEntry), opts ...jetstream.WatchOpt) (complete bool, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	watcher, err := kv.WatchKeys(ctx, keys, opts...)
	if err != nil {
		return false, err
	}
	updates := watcher.Updates()
	for {
		select {
		case <-ctx.Done():
			go kv.retireRead(watcher, updates)
			return false, nil
		case entry, open := <-updates:
			switch {
			case !open:
				return false, nil
			case entry != nil:
				take(entry)
			default:
				stopped := stopAside(watcher)
				go kv.drainAfterStop(updates, stopped)
				select {
				case <-stopped:
				case <-ctx.Done():
				}
				return true, nil
			}
		}
	}
}

func DrainWatcher(watcher jetstream.KeyWatcher) {
	for range watcher.Updates() {
	}
}

const AbandonedWatcherDrain = time.Second

func (kv KeyValue) retireWatcher(watcher jetstream.KeyWatcher) {
	kv.retireRead(watcher, watcher.Updates())
}

func (kv KeyValue) retireRead(watcher jetstream.KeyWatcher, updates <-chan jetstream.KeyValueEntry) {
	kv.drainAfterStop(updates, stopAside(watcher))
}

func stopAside(watcher jetstream.KeyWatcher) <-chan struct{} {
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		eventline.APIError("stopAside", "CONSUMER.DELETE", watcher.Stop())
	}()
	return stopped
}

func (kv KeyValue) drainAfterStop(updates <-chan jetstream.KeyValueEntry, stopped <-chan struct{}) {
	for {
		select {
		case _, open := <-updates:
			if !open {
				<-stopped
				return
			}
		case <-stopped:
			kv.drainStopped(updates)
			return
		}
	}
}

func (kv KeyValue) drainStopped(updates <-chan jetstream.KeyValueEntry) {
	bound := kv.owner.ownClock().NewTimer(AbandonedWatcherDrain)
	defer bound.Stop()
	expired := bound.C()
	for {
		select {
		case _, open := <-updates:
			if !open {
				return
			}
		case <-expired:
			return
		}
	}
}
