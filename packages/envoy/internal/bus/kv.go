package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"runtime/debug"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/clock"
)

// KeyValue is a KV handle that checks a key before nats.go builds a subject from it, since nats.go
// checks only the characters a key may hold: a key whose subject would reach past maxSubjectBytes is
// ErrTooLarge, and one NATS would not accept in a subject (an empty token, `a..b`, which nats.go
// allows, or whitespace) is ErrInvalidSubject, each refused before anything is sent. nats.go's own
// refusal of a key outside its alphabet is named the ErrInvalidKey it is (invalidKey), so every
// key a call refuses however often it is named is an ErrRefused. A write (Put, PutString, Create,
// Update, CreateWithin, UpdateWithin, PutWithin) is held to the longest subject any call on its key
// builds, a watcher's create request, so a key written through it stays readable, watchable and
// deletable, and a value the bus refuses for its size, past the server's max payload or the
// bucket's largest value, is ErrTooLarge naming the size and the bound (tooLarge). Any other call
// is held only to the subject it builds itself, so a key an earlier build stored past the write
// bound still lists and deletes, and still reads while its get fits: a store serves it or skips it,
// and a reaper removes it.
//
// A write the server answers "no response from stream" while the bucket's stream is there is sent
// again within its bound (writtenOn, sentAgainWhileNoStream), since a stream whose leader has just
// taken the lead answers so until it serves: a legacy write (Put, PutString, Create, Update,
// Delete, Purge) for up to the handle's noStreamWait, and a write under its caller's context
// (CreateWithin, UpdateWithin, PutWithin, DeleteWithin) within that and its caller's context too.
// On a stream-not-found answer to the bucket's STREAM.INFO, which a lagging member holding the
// assignment can also give before building its local copy, the meta leader's $JS.API.STREAM.NAMES
// tells an applied recreation from a deletion, falling back to stop if refused or unanswered
// (streamGone).
//
// Every read and write goes through the bucket's legacy nats.KeyValue, except these. What
// nats.go runs as a watcher, a watch of the bucket (WatchKeys, WatchFilteredKeys) and a key's
// history (ReadHistory), goes through the same bucket's jetstream.KeyValue instead, and so do the
// reads and writes a caller bounds by a context of its own (GetWithin, CreateWithin, UpdateWithin,
// PutWithin and DeleteWithin, and DeleteAt's and DeleteAtRead's deletes, which are DeleteWithin's),
// since the legacy handle's take none and wait out its JetStream MaxWait.
// ReadStreamState, tooLarge's read of the bucket's largest value and internal/kvchunk's
// PurgeMarkers, which purges chunk markers, reach the bucket's stream through the connection's
// jetstream context (streams), while Status reads the stream through the legacy handle. The
// reads of one key's messages on the bucket's stream make nats.go's legacy GetLastMsg or GetMsg
// call on that jetstream context's connection: the leader-answered reads of one key
// (leaderMessage, for NewestFromLeader, ReadFromLeader, GetFromLeader and GetLatestFromLeader,
// and for GetRevisionFromLeader) and GetLatest's marker
// read (newestMessage, for newestMarker) each make one. nats.go's legacy KV watcher, which its
// legacy Watch, History and Keys all run, arms an init timer while its scan is pending whose
// callback can send on the channels the subscription's end has just closed, a "send on closed
// channel" panic in a goroutine nats.go owns (the `initDoneTimer.Reset` of
// `(*kvs).WatchFiltered` in v1.55.0). The jetstream package's watcher has no
// such timer and closes its updates only on the subscription goroutine's own exit (its own
// `(*kvs).WatchFiltered`). So the legacy handle is held unexported and KeyValue forwards only the
// calls it checks: nothing can reach the legacy handle's Watch, WatchAll, WatchFiltered, History,
// Keys or ListKeys through a KeyValue, and a call to one does not compile. A legacy handle cannot
// name the connection it was opened on, so every constructor takes it.
//
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// A handle whose connection a client owns waits for each request it makes beside that client's
// watch of the connection (watched, watchedOn): Get, GetRevision, Put, PutString, Create, Update,
// Delete, Purge, Status, ReadStreamState, tooLarge's read of the stream, the open of the jetstream
// handle (wrapKeyValue) and a watcher's stop (KeyWatcher.Stop). nats.go's KV calls wait on its
// shared response subscription until their own MaxWait and fail no request its connection drops,
// so a call whose reply the drop lost answers ErrRequestLostWithConnection at the loss instead, and
// a running client's close of its connection is that loss too, as is a call on a handle of a
// connection the running client has since replaced (watchedOn); a stopped client's close stays
// nats.ErrConnectionClosed. A call made inside BoundedOn or BoundedOnConnection takes that watch
// too, and they read its loss as their own.
//
// EnsureKeyValue and OpenKeyValue are how the listener and Dispatch open their buckets, except the
// known-session store's, which OpenKeyValueWaiting opens with a wait of its own, and WrapKeyValue
// pairs a legacy handle a caller already holds with its connection. A test that injects faults
// builds its handle with NewKeyValue, from the legacy handle (Legacy), the jetstream one
// (WatchHandle) and the jetstream context (Streams) it wraps. A write fault goes into both handles:
// a write under its caller's context (CreateWithin, UpdateWithin, PutWithin, DeleteWithin) goes
// through the jetstream handle, so a test that wraps the legacy handle alone misses every such
// write. A zero KeyValue has none of them and is a programming error: every call on it panics.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// EnsureKeyValue and OpenKeyValue are how the listener and Dispatch open every bucket, and
// WrapKeyValue pairs a legacy handle a caller already holds with its connection. A test that
// injects faults builds its handle with NewKeyValue, from the legacy handle (Legacy), the jetstream
// one (WatchHandle) and the jetstream context (Streams) it wraps. A write fault goes into both
// handles: a write under its caller's context (CreateWithin, UpdateWithin, PutWithin,
// DeleteWithin) goes through the jetstream handle, so a test that wraps the legacy handle alone
// misses every such write. A zero KeyValue has none of them and is a programming error: every call
// on it panics.
=======
// OpenKeyValueAtStart and OpenKeyValue are how the listener and Dispatch open every bucket, and
// WrapKeyValue pairs a legacy handle a caller already holds with its connection. A test that
// injects faults builds its handle with NewKeyValue, from the legacy handle (Legacy), the jetstream
// one (WatchHandle) and the jetstream context (Streams) it wraps. A write fault goes into both
// handles: a write under its caller's context (CreateWithin, UpdateWithin, PutWithin,
// DeleteWithin) goes through the jetstream handle, so a test that wraps the legacy handle alone
// misses every such write. A zero KeyValue has none of them and is a programming error: every call
// on it panics.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
type KeyValue struct {
	// legacy is the bucket's legacy handle, which every checked read goes through, and every write
	// a caller does not bound by its context. It is not embedded, so none of its watcher calls is
	// promoted.
	legacy nats.KeyValue
	// watch is the same bucket as a jetstream handle, the one every watch of the bucket, every
	// read of a key's history and every call a caller bounds by its context (GetWithin and the
	// rest) go through.
	watch jetstream.KeyValue
	// streams is the same connection's jetstream context. ReadStreamState, tooLarge's read of the
	// bucket's largest value and internal/kvchunk's PurgeMarkers (through Streams) reach the
	// bucket's stream through it, each fetching the stream afresh; Status reads it through the
	// legacy handle instead. leaderMessage, and newestMessage for GetLatest's marker read, take
	// its connection for their reads of one key's messages.
	streams jetstream.JetStream
	// owner is the client that owns the connection streams is on, found once when the handle is
	// built (clientOwning), whose record of the server's refusals the handle's calls read
	// (refusedOn, refusedAfterOn, watchRefused); nil on a connection no client owns.
	owner *Client
	// noStreamWait is how long a write the server answers "no response from stream" is sent again
	// (writtenOn): RequestTimeout when zero, as every constructor leaves it. A test sets its own.
	noStreamWait time.Duration
	// sends is the series every write and delete kv sends is counted on, one Inc for each send
	// (CountingSends, countSend); nil, as every constructor leaves it, counts nothing.
	sends Sent
	// createConfirmed is whether the create-only open that built the handle had its own create
	// confirmed by a cluster's answer, which carries did_create (CreateConfirmedByServer).
	createConfirmed bool
	// defaultWait is the wait OpenKeyValueWaiting gave the handle: the default timeout of its
	// jetstream handle, which a request through it with no deadline of its own waits, and the bound
	// of a watcher's create where no client's request wait bounds it (watchWithin). Zero for every
	// other constructor, whose handle waits the owning client's default timeout
	// (WithJetStreamDefaultTimeout), or that client's request wait where it sets none
	// (jetStreamOptions). A reopen of
	// the bucket reads it (DefaultWait).
	defaultWait time.Duration
}

// DefaultWait is the wait OpenKeyValueWaiting gave kv's jetstream handle, and zero for a handle
// another constructor made, so a reopen of the bucket on a new connection (kvwatch's Rewatch)
// opens it with the same wait.
func (kv KeyValue) DefaultWait() time.Duration {
	return kv.defaultWait
}

// RequestTimeout bounds a JetStream request or call where its caller sets it: one send of a
// request, such as the STREAM.INFO that opens the jetstream handle or a read of a stream, or a
// whole bounded read, such as a key's history.
// It is the JetStream MaxWait the listener and Dispatch open their legacy handles
// with, so a read moved off the legacy handle waits no longer than it did there, and no less,
// whatever MaxWait the legacy handle carries. A start that sends a request again because the
// server left it unanswered takes that bound once per send (sentAgain, wrapKeyValue for a
// start's caller), so the bound is one send's and not one step's: what a step of
// OpenKeyValueAtStart costs is counted in that function's doc. A deadline the bus arms from it runs on the clock of
// the client that owns the connection (WithClock, clientOwning), through clock.WithShownTimeout so
// nats.go still reads a deadline, and on the wall clock for a connection no client owns. A client
// that set WithBucketReadTimeout bounds each such send by that bound instead
// (ownBucketReadTimeout). The one exception is the span a write no stream took is sent again over
// (noStreamWait, writtenOn), which RequestTimeout sets too: the bus arms it on the wall clock,
// where the legacy handle's own wait runs, whatever clock the owning client holds.
const RequestTimeout = 10 * time.Second

// WithBucketReadTimeout sets the bound the bus arms itself, on the client's clock, in place of
// RequestTimeout, for a bucket read on the client's connection whose caller holds no deadline of
// its own. The bound is one send's for a handle's open (wrapKeyValue), ReadStreamState, a read from
// the stream's leader (leaderMessage) and the stream read behind a too-large write (tooLarge). It is
// the whole read's for the listing of a bucket's keys and entries (StoredKeys, HeldEntries), whose
// sends share it. A d of zero or less keeps RequestTimeout. It is for a test build of a program
// that connects through this package, whose process no clock or option of a test reaches:
// cmd/listener's main sets it only from its test-build variable (storeRequestWaitBuild), which is
// empty in every deployed build. A test's own client holds that bound on its clock instead
// (WithClock), and one that must keep the real clock, as a client whose server the row stops and
// starts must, sets the time left to its give-up here.
// No deployment sets it, and production keeps RequestTimeout's 10 s.
func WithBucketReadTimeout(d time.Duration) ConnectOption {
	return clientOption(func(o *connectOpts) { o.bucketReadTimeout = d })
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// WithJetStreamDefaultTimeout has every jetstream handle the bus opens on the client's connection,
// the one a KV handle's watches and its calls under a context go through (wrapKeyValue, so
// EnsureKeyValue's, OpenKeyValue's and WrapKeyValue's), take d as nats.go's default timeout
// (jetstream.WithDefaultTimeout): the bound nats.go gives each request on that handle whose context
// names no deadline, a write's acknowledgement (CreateWithin, UpdateWithin, PutWithin, DeleteWithin)
// and a read of a key or of the stream, in place of the client's request wait (jetStreamWait), which
// no clock of the client's (WithClock) reaches. A handle opened with a wait of its own
// (OpenKeyValueWaiting, the known-session store's serve wait) waits that wait instead: its option
// comes after the client's and wins. A d of zero or less keeps the client's request wait, as a
// client without the option does. It gives a caller a handle wait apart from the client's request
// wait, which bounds the client's legacy JetStream contexts as well and which test builds of
// cmd/listener set (listenerRequestWaitOptions, natsStart.options); a caller that wants the two
// alike, as a test's held client does (bustest.Held), needs no option here. No build of a program
// sets it, so it changes no deployed client's waits.
func WithJetStreamDefaultTimeout(d time.Duration) ConnectOption {
	return clientOption(func(o *connectOpts) { o.jetStreamDefaultTimeout = d })
}

// jetStreamOptions are the options of each jetstream handle the bus opens on the client's
// connection (wrapKeyValue): the default timeout WithJetStreamDefaultTimeout set, and the client's
// request wait (jetStreamWait: RequestTimeout unless WithRequestWait set another, and
// RequestTimeout for a zero-value Client and for a connection no client owns) where it set none or
// one of zero or less. So a call through the handle under a context with no deadline waits the
// 10 s every store's legacy handle waits in production, where the jetstream package would bound it
// by 5 s of its own. A request wait of zero or less, which only a test's option makes, sets no
// option at all: the jetstream package refuses a default timeout of zero or less, and every bucket
// open on the client would fail with it.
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

// OpenKeyValue opens the existing KV bucket named bucket on conn, through js, and creates nothing,
// as a rebuild does. It raises nothing either: the start that opened the bucket with EnsureKeyValue
// did that. Both of its requests end when ctx does: the jetstream handle's open is made under ctx,
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// OpenKeyValue opens the existing KV bucket named bucket on conn, through js, and creates nothing,
// as a rebuild does. It raises nothing either: the start that opened the bucket with EnsureKeyValue
// did that. Both of its requests end when ctx does: the jetstream handle's open is made under ctx,
=======
// OpenKeyValue opens the existing KV bucket named bucket on conn, through js, and creates and
// raises nothing, as a rebuild does: the provisioning step made it. Both of its requests end when
// ctx does: the jetstream handle's open is made under ctx,
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
// and the legacy lookup (js.KeyValue, whose STREAM.INFO nats.go gives no context: the call takes
// none and reads js's MaxWait alone) is waited for only until ctx ends, its answer then dropped
// (Bounded; the lookup changes nothing, so a dropped one leaves nothing behind). A reconnect hook
// gives it the run's context, so a lookup sent on a connection that then drops ends the hook at
// the drop. An open while the bus reconnects fails as ErrReconnecting: a wait that ends first
// (Bounded), or a lookup nats.go refused (namedJetStream).
//
// A lookup the server refuses under the connection's grant ends with that refusal as soon as the
// server reports it, as OpenKeyValueAtStart's lookup does (readsRefusals): an error naming
// ErrPublishDenied and the subject, `bus: NATS denied the publish to
// "$JS.API.STREAM.INFO.KV_<bucket>": ...`, where the server's silence would otherwise read as a
// bare timeout at the end of js's MaxWait. So a caller that opens a bucket its grant may not cover
// names the subject the grant is missing.
func OpenKeyValue(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, bucket string) (KeyValue, error) {
	return openExisting(ctx, conn, js, bucket)
}

// OpenKeyValueWaiting is OpenKeyValue for a store whose bucket calls after the open each wait wait
// for an answer where the call's own context names no deadline: the jetstream handle a write under
// its caller's context goes through (CreateWithin, UpdateWithin, PutWithin, DeleteWithin, and
// GetWithin's read) is made with wait as its default timeout (jetstream.WithDefaultTimeout), where
// a request through it would otherwise wait the owning client's default timeout
// (WithJetStreamDefaultTimeout), or that client's request wait where it sets none; wait wins over
// the client's default. A watcher's create, which goes through a push context of nats.go's own that
// the default does not reach, is held to wait where no request wait of the owning client holds it
// (watchWithin); the legacy handle waits js's MaxWait, which its caller sets. A write or a read
// whose context names a deadline keeps that context's end, as with OpenKeyValue; a watcher's
// create ends at the earlier of its context's end and wait. wait must be positive; DefaultWait
// reads it back.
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
	if err != nil {
		return KeyValue{}, err
	}
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	return wrapKeyValue(ctx, conn, kv, false, oneSend, opts...)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	return wrapKeyValue(ctx, conn, kv, false, oneSend)
=======
	return wrapKeyValue(ctx, conn, kv, oneSend)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
}

// WrapKeyValue pairs kv, a legacy handle opened on conn, with the jetstream handle of the same
// bucket on conn that its watches go through. Opening that handle is one STREAM.INFO, bounded by
// RequestTimeout, and one send of it. The bucket is read as it is: a caller that holds a handle
// on it has had an answer for it already. A start opens its handles through OpenKeyValueAtStart
// instead, which sends its handle open again (wrapKeyValue).
func WrapKeyValue(conn *nats.Conn, kv nats.KeyValue) (KeyValue, error) {
	return wrapKeyValue(context.Background(), conn, kv, oneSend)
}

// startSendsAgain and oneSend are wrapKeyValue's sendAgain, named at the call so the two readings
// of an unanswered handle open are told apart where they are chosen: a program's start sends the
// open again (sentAgain), and every other caller sends it once.
const (
	startSendsAgain = true
	oneSend         = false
)

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// wrapKeyValue is WrapKeyValue, with two things its callers choose, under ctx, which bounds the
// handle's open as well as RequestTimeout does, and the options its jetstream handle is made with
// (OpenKeyValueWaiting's wait). Its lines, the WARNs of a wait on the member and of an open sent
// again, go where the client owning conn writes (loggerOwning). The jetstream handle it opens takes
// the owning client's default timeout (WithJetStreamDefaultTimeout), and that client's request
// wait where it sets none, which a connection no client owns waits too (jetStreamOptions); a wait
// among opts, set after it, wins.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// wrapKeyValue is WrapKeyValue, with two things its callers choose, under ctx, which bounds the
// handle's open as well as RequestTimeout does. Its lines, the WARNs of a wait on the member and
// of an open sent again, go where the client owning conn writes (loggerOwning).
=======
// wrapKeyValue is WrapKeyValue, with what its callers choose, under ctx, which bounds the handle's
// open as well as RequestTimeout does. Its lines, the WARNs of an open sent again, go where the
// client owning conn writes (loggerOwning).
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
//
// sendAgain says the caller is OpenKeyValueAtStart, so each send of that read is sent again when
// the server leaves it unanswered (readAgain), which a member whose meta leader is changing does.
// So a start's send is waited for up to its read limit, 630 ms first and twice that after each
// send left unanswered, up to RequestTimeout (readAgain); a start's waits last as long as its
// ctx, which OpenKeyValueAtStart bounds by the start's hang guard (startHangGuard, unless
// WithStartHangGuard set another); and any other caller is one send, bounded by RequestTimeout as a
// lone read is. One send is right there because such a caller waits on a budget of its own:
// roles.Buckets.bucket, for one, opens a bucket again for a read whose caller waits two seconds for
// it, and an open that kept sending would leave that read and every one after it unanswered rather
// than save a start.
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
func wrapKeyValue(ctx context.Context, conn *nats.Conn, kv nats.KeyValue, created, sendAgain bool, opts ...jetstream.JetStreamOpt) (KeyValue, error) {
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
func wrapKeyValue(ctx context.Context, conn *nats.Conn, kv nats.KeyValue, created, sendAgain bool) (KeyValue, error) {
=======
func wrapKeyValue(ctx context.Context, conn *nats.Conn, kv nats.KeyValue, sendAgain bool) (KeyValue, error) {
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	// Its lines go where the client owning conn writes, and where slog.Default() points at each
	// line when no client owns it: every caller of this function wants that one reading.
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
	// The open is one STREAM.INFO of the bucket's stream, read for the server's refusal as every
	// request of a start is (refusedBy): the jetstream API has no context to wrap, so the send is.
	// The send is waited for beside the watch of conn (watchedOn), so an open whose reply the
	// connection's loss cut off answers ErrRequestLostWithConnection at the loss rather than at
	// its bound, an open nats.go refuses while it reconnects answers ErrReconnecting, and a start
	// that sends again (readAgain) sends once the connection is back.
	open := func() (jetstream.KeyValue, error) {
		ctx, cancel := clock.WithShownTimeout(owner.ownClock(), ctx, owner.ownBucketReadTimeout())
		defer cancel()
		return refusedBy(owner, []string{jsAPI("STREAM.INFO", "KV_"+kv.Bucket())}, func() (jetstream.KeyValue, error) {
			return watchedOn(context.Background(), owner, conn, func() (jetstream.KeyValue, error) { return js.KeyValue(ctx, kv.Bucket()) })
		})
	}
	if sendAgain {
		send := open
		open = func() (jetstream.KeyValue, error) { return readAgain(ctx, logger, request, readLimitOf(ctx), send) }
	}
	watch, err := open()
	if err != nil {
		return KeyValue{}, fmt.Errorf("open the jetstream handle of KV bucket %s: %w", kv.Bucket(), err)
	}
	return KeyValue{legacy: kv, watch: watch, streams: js, owner: owner}, nil
}

// NewKeyValue pairs kv with watch, a jetstream handle of the same bucket, and streams, the jetstream
// context its stream is read through, without a round trip: for a test that wraps any of them to
// inject a fault.
func NewKeyValue(kv nats.KeyValue, watch jetstream.KeyValue, streams jetstream.JetStream) KeyValue {
	var owner *Client
	if streams != nil {
		owner = clientOwning(streams.Conn())
	}
	return KeyValue{legacy: kv, watch: watch, streams: streams, owner: owner}
}

// Legacy is the legacy handle kv's checked reads go through, and the writes a caller does not bound
// by its context, for a test that wraps it to inject a fault (NewKeyValue): a write under its
// caller's context goes through WatchHandle instead, so a write fault needs a twin there too.
// Production code calls kv's own methods, which check the key first.
func (kv KeyValue) Legacy() nats.KeyValue {
	return kv.legacy
}

// Opened reports whether kv is a handle on a bucket rather than the zero value, for a caller that
// opens its bucket once and keeps it (the webhook redelivery sweep's openState).
func (kv KeyValue) Opened() bool {
	return kv.legacy != nil
}

// CreateConfirmedByServer reports whether a successful CreateMissingCopiedBucket got a
// clustered STREAM.CREATE answer with did_create. A standalone server or a context that
// hides the field cannot confirm which client created the bucket.
func (kv KeyValue) CreateConfirmedByServer() bool {
	return kv.createConfirmed
}

// WatchHandle is the jetstream handle kv's watches and its calls under a context (GetWithin,
// CreateWithin, UpdateWithin, PutWithin, DeleteWithin, and so DeleteAt's and DeleteAtRead's
// deletes) go through, for a test that wraps it to inject a fault (NewKeyValue).
func (kv KeyValue) WatchHandle() jetstream.KeyValue {
	return kv.watch
}

// Streams is the jetstream context kv's stream is read through.
func (kv KeyValue) Streams() jetstream.JetStream {
	return kv.streams
}

// Conn is the connection kv's calls go on, the one its jetstream context was opened on, and nil
// for a handle a test built with no jetstream context. A caller that bounds a call on kv by its
// own deadline passes it to Bounded, which waits for it while nats.go reconnects it.
func (kv KeyValue) Conn() *nats.Conn {
	if kv.streams == nil {
		return nil
	}
	return kv.streams.Conn()
}

// Bucket is the name of the bucket kv is a handle on.
func (kv KeyValue) Bucket() string {
	return kv.legacy.Bucket()
}

// WatchKeys watches the keys matching keys (jetstream.AllKeys for every key) through kv's jetstream
// handle, checking keys against the subject a watcher's create request builds. nats.go ties the
// subscription's life to ctx, which it uses for the consumer's create request (js.go:1970-1973)
// and subscription lifetime (js.go:2072-2077). The watcher ends at ctx's deadline, so one that
// follows the bucket takes a ctx without one, and the caller cancels ctx once it has stopped the
// watcher, or the goroutine nats.go parks on ctx.Done() outlives the watch. On a connection whose
// owning client set a request wait (WithRequestWait), that wait bounds the create, on the client's
// clock, and ends nothing once the create has returned (watchWithin); on a handle opened with a wait
// of its own (OpenKeyValueWaiting) and no such request wait, the handle's wait does, the same way.
// Otherwise a ctx without a deadline bounds the create by the JetStream request wait of the handle's
// legacy push context, 5 s (js.go:303, jsm.go:1844-1846).
//
// A nil entry ends only the watch's first delivery. If another client writes a key again during
// that delivery, its new message can come after the nil entry even if the watch did not deliver
// the old one. A reader that must see every key reads the stream's key list (StoredKeys), as
// kvwatch.ScanExistingKeys does. The watcher closes its updates only when its subscription ends.
// Whoever stops it keeps reading until then, since nats.go's delivery blocks on a full 256-entry
// buffer. The watcher is the bus's own (KeyWatcher), whose Stop ends at its connection's loss.
func (kv KeyValue) WatchKeys(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (*KeyWatcher, error) {
	if err := kv.check(keys, watchOverhead(kv.Bucket())); err != nil {
		return nil, err
	}
	watcher, err := kv.watchRefused(ctx, kv.watchCreate([]string{keys}), func(ctx context.Context) (jetstream.KeyWatcher, error) {
		return kv.watch.Watch(ctx, keys, opts...)
	})
	return watcher, kvAnswer(keys, err)
}

// WatchFilteredKeys is WatchKeys over several key patterns at once, the watch a caller that reads
// a window of a time-keyed bucket needs (the webhook redelivery index): one watcher, one
// consumer, and the subjects of every pattern on it. Each pattern is checked as WatchKeys checks
// its own, since each becomes a filter subject of the same create request.
func (kv KeyValue) WatchFilteredKeys(ctx context.Context, keys []string, opts ...jetstream.WatchOpt) (*KeyWatcher, error) {
	for _, key := range keys {
		if err := kv.check(key, watchOverhead(kv.Bucket())); err != nil {
			return nil, err
		}
	}
	watcher, err := kv.watchRefused(ctx, kv.watchCreate(keys), func(ctx context.Context) (jetstream.KeyWatcher, error) {
		return kv.watch.WatchFiltered(ctx, keys, opts...)
	})
	return watcher, kvAnswer(keys, err)
}

// watchWithin runs create under ctx, held to the request wait of the client that owns kv's
// connection (WithRequestWait), or, where that client sets none or no client owns the connection,
// to the default wait OpenKeyValueWaiting gave kv (DefaultWait), on that client's clock
// (WithClock), the real one where no client owns the connection. nats.go sends the consumer create
// under the context it is given and ends the subscription with it (WatchKeys), and no option
// reaches the push context the create goes through (jetstream/kv.go:891-903). So the wait is a
// timer that ends that context only while the create is in flight, and the context is shown a
// deadline (clock.WithShownDeadline), so nats.go adds no wait of its own.
//
// A watcher the create returns before the wait passes lives until ctx ends. One it returns after
// ctx ended goes to the caller to retire, as it does with no wait, and a context error is then
// ctx's own. Once the wait has passed under a live ctx the answer is an error that wraps
// context.DeadlineExceeded, which unanswered reads as no answer, and a watcher the create still
// returned is this function's to retire (retireWatcher), on a goroutine of its own. Any other
// error is the create's own, a context error it ends with under a live ctx before the wait passes
// among them: only the wait's end makes a timeout of a cancellation. A create that fails releases
// its context. A handle with no default wait whose client has no request wait, as no deployed
// client has one, and such a handle on a connection no client owns run create under ctx as it is.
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
	shown, _ := clock.WithShownDeadline(life) // the view arms nothing, so its function releases nothing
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

// The subjects nats.go builds from a key of bucket, each as the bytes it puts around the key. A put
// or a delete publishes to `$KV.<bucket>.<key>`; a get is a direct get,
// `$JS.API.DIRECT.GET.KV_<bucket>.$KV.<bucket>.<key>`; a watch or a history creates a watcher on the
// key, `$JS.API.CONSUMER.CREATE.KV_<bucket>.<name>.$KV.<bucket>.<key>`, whose consumer name nats.go
// makes eight bytes, the longest of the three. A get by revision names no key in its subject.
func putOverhead(bucket string) int {
	return len("$KV..") + len(bucket)
}

func getOverhead(bucket string) int {
	return len("$JS.API.DIRECT.GET.KV_.") + len(bucket) + putOverhead(bucket)
}

func watchOverhead(bucket string) int {
	return len("$JS.API.CONSUMER.CREATE.KV_..00000000") + len(bucket) + putOverhead(bucket)
}

// check refuses key when the subject a call puts overhead bytes around it would be refused.
func (kv KeyValue) check(key string, overhead int) error {
	if limit := maxSubjectBytes - overhead; len(key) > limit {
		return fmt.Errorf("%w: a key of %d bytes, past %d", ErrTooLarge, len(key), limit)
	}
	if !validSubject(key) {
		return fmt.Errorf("%w: key %q", ErrInvalidSubject, key)
	}
	return nil
}

func (kv KeyValue) write(key string) error {
	return kv.check(key, watchOverhead(kv.Bucket()))
}

func (kv KeyValue) deleteCheck(key string) error {
	return kv.check(key, putOverhead(kv.Bucket()))
}

// invalidKey names nats.go's refusal of a key outside its key alphabet (nats.ErrInvalidKey, or
// jetstream.ErrInvalidKey on a watch through the jetstream handle) as the ErrInvalidKey it is,
// naming key. nats.go checks the alphabet before it sends anything (an exact key on a read, write
// or delete, a search key on a watch), so every call through the handle reads its answer rather
// than repeat its check. RefusesRead and RefusesWrite are the exceptions, and so is the count of a
// send (countSend): they answer without calling nats.go, so they repeat the check as natsKeyValid,
// which must follow nats.go's validKeyRe on every upgrade.
func invalidKey(key any, err error) error {
	if errors.Is(err, nats.ErrInvalidKey) || errors.Is(err, jetstream.ErrInvalidKey) {
		return fmt.Errorf("%w: key %q: %w", ErrInvalidKey, key, err)
	}
	return err
}

// kvAnswer is err, the answer of a call on key through the handle, with the two refusals nats.go
// makes before it sends anything named: a key outside its alphabet (invalidKey), and a send while
// it reconnects the connection, which with the reconnect buffer off it refuses at once
// (Reconnecting). So a call on a bucket while the bus reconnects fails with an error that says so,
// and that was not sent. A call a caller bounds by its deadline waits for the connection first
// (Bounded), and meets the refusal only when the connection drops again before its send.
func kvAnswer(key any, err error) error {
	return Reconnecting(invalidKey(key, err))
}

// jsStreamMessageExceedsMaximum is nats-server's code for a message larger than its stream takes
// (JSStreamMessageExceedsMaximumErr): for a bucket, a value past the bucket's largest value
// (nats.KeyValueConfig.MaxValueSize). nats.go names no constant for it.
const jsStreamMessageExceedsMaximum = 10054

// MaxPayload is the largest message, headers and value together, that the server this handle's
// connection is on takes now (nats.Conn.MaxPayload, from the server's INFO, which a reconnect to
// another server renews). A caller that lays a value out to fit one message reads it at each
// write, so a server that raises or lowers its max payload changes the layout with no new build.
func (kv KeyValue) MaxPayload() int {
	return int(kv.streams.Conn().MaxPayload())
}

// tooLarge names the bus's refusal of a write of value bytes under key for the value's size as the
// ErrTooLarge it is. For nats.go's refusal before a send (nats.ErrMaxPayload), an owned handle
// reports the last observed payload limit, if known, without taking the connection lock again.
// For a stream's refusal (jsStreamMessageExceedsMaximum), it reads the bucket's limit from the
// stream and leaves the limit out if the read fails. The same write is refused at every retry,
// so its caller answers it as the caller's own input, a 413, rather than as a bus that did not
// answer. Any other error is returned as it is.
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
	// The request can wait for nats.go's connection lock before the send or after its context
	// ends, so an owned handle waits for it only until RequestTimeout, and until the loss of its
	// connection (watchedOn): the diagnostic needs no retry.
	stream, streamErr := watchedOn(ctx, kv.owner, kv.Conn(), func() (jetstream.Stream, error) {
		return kv.streams.Stream(ctx, "KV_"+bucket)
	})
	if streamErr != nil {
		return fmt.Errorf("%w: a value of %d bytes for key %q past the largest value of bucket %s: %w", ErrTooLarge, value, key, bucket, err)
	}
	return fmt.Errorf("%w: a value of %d bytes for key %q past the largest value of bucket %s, %d bytes with its headers: %w",
		ErrTooLarge, value, key, bucket, stream.CachedInfo().Config.MaxMsgSize, err)
}

// full names a write the bucket refused because it holds its byte limit as the kind of
// ErrStoreFull that names the bucket (bucketFull), and returns any other error, nil among them, as
// it is. Put, PutString, Create, Update, Delete and Purge each answer through it, and so do the
// writes under a caller's context, CreateWithin, UpdateWithin, PutWithin and DeleteWithin, whose
// server answer legacyAnswer names as the *nats.APIError bucketFull reads: a delete or a purge is
// a marker the bucket stores as a message, which a full bucket refuses as it refuses a value
// (nats-server's DiscardNew), unless it replaces a larger record of the same key.
func (kv KeyValue) full(err error) error {
	if err == nil {
		return nil
	}
	return bucketFull(kv.Bucket(), err)
}

// Get reads key's latest value from the bucket.
//
// The read is a direct get, as every read of this build's buckets is but an edge listener's, which
// is a get from the stream's leader (WithStreamMessageReads): nats.go sends a KV get
// to the stream's $JS.API.DIRECT.GET subject whenever that stream carries AllowDirect, and every
// bucket here carries it. The provisioning step makes every bucket with AllowDirect set, as
// nats.go's CreateKeyValue does, and nats.KeyValueConfig holds no field that unsets it;
// mapStreamToKVS, which both CreateKeyValue and KeyValue return a handle through, reads that
// stream's AllowDirect back as the handle's useDirect (readsDirect); and kvs.get passes
// nats.DirectGet to the GetLastMsg behind every read that flag is
// set on. Neither KV surface takes a per-read option for it: the legacy nats.KeyValue.Get takes a
// key alone and jetstream.KeyValue.Get a context and a key, and the jetstream side builds the
// same read (prepareKeyValueConfig sets AllowDirect, its own mapStreamToKVS sets useDirect, and
// stream.getMsg sends the direct get an AllowDirect stream asks for). So with a bucket of more
// than one copy a copy answers the read, one the queue group hands it at 90% caught up rather than
// when it is current, and what it answers stands up to one write behind the
// bucket's leader. No test here reads a lagging copy: that takes a cluster, and these tests run
// one server.
//
// A read the stream's leader answers exists, and Get makes none outside an edge listener:
// js.GetLastMsg(stream, subject) without nats.DirectGet is a STREAM.MSG.GET, which the leader
// answers, and the listener's grant holds $JS.API.STREAM.MSG.GET.KV_<bucket> for every bucket it
// opens (infra/core's bucketPermissions), so it is this build's choice and not its permissions.
// What that read answers is a raw stream message rather than a KV entry, so each caller would decode
// the KV operation markers nats.go's KV decodes for it today -- the KV-Operation header's DEL and
// PURGE, which the legacy kvs.get and the jetstream package's own kvs.get both answer
// ErrKeyDeleted for -- to tell a deleted record from a live one, in each of the two reads the
// repair makes (session.SessionRegistry.Refresh, store.Registry.RefreshAt). The window the direct
// get leaves is one write wide and is closed without that decoding: a delete and a registration
// each repair the session's consumer from the bucket's newest record and row (cmd/listener's
// registeredTarget, which states what a copy behind costs that repair), and the session's next
// heartbeat registers again.
func (kv KeyValue) Get(key string) (nats.KeyValueEntry, error) {
	if err := kv.check(key, getOverhead(kv.Bucket())); err != nil {
		return nil, err
	}
	entry, err := refusedAfterOn(kv, kv.getSubjects(key), watched(kv, func() (nats.KeyValueEntry, error) { return kv.legacy.Get(key) }))
	return entry, kvAnswer(key, err)
}

// LatestEntry is what GetLatest and GetLatestFromLeader answer for a key: Entry, the value the read
// found, nil where it answered nats.ErrKeyNotFound, and Revision, the revision a write over what
// the read found is conditioned on - the value's, a delete or purge marker's where that is the
// key's newest entry, and 0 where the bucket holds no entry for the key at all. GetLatestFromLeader
// answers one case more: a put the server wrote (isServerWritten) is Entry nil beside
// nats.ErrKeyNotFound, with the revision that put is stored at, so a write conditioned on it
// replaces that put (internal/session's readEntryFromLeader reads it so).
type LatestEntry struct {
	Entry    nats.KeyValueEntry
	Revision uint64
}

// GetLatest reads key as Get reads it and also answers the revision a write over what it found is
// conditioned on (LatestEntry). Get reports a key whose newest entry is a delete or purge marker
// as nats.ErrKeyNotFound and hides the marker's revision (nats.go@v1.55.0 kv.go:617-627, whose get
// answers nats.ErrKeyDeleted at kv.go:684-693), and so does this, with the marker's revision
// beside the error.
//
// That revision is what a write that must land only over the very entry its plan read names:
// Update at it, which nats.go sends with Nats-Expected-Last-Subject-Sequence for every revision, 0
// included (kv.go:784-804), so the stream refuses it over any entry stored since, and Update at 0
// over any entry at all, a marker included. Create cannot be that write: refused over a marker,
// nats.go's Create reads the key again and updates at that marker's revision (kv.go:729-739), so a
// create planned before a delete, or abandoned and landing after one, lands over that delete.
//
// A key Get finds is answered by that one read. A key it reports not found is read once more, for
// the marker, as the stream's newest message on the key's subject (newestMarker): the same direct
// get, `$JS.API.DIRECT.GET.KV_<bucket>.$KV.<bucket>.<key>`, that nats.go's kvs.get sends through
// GetLastMsg with nats.DirectGet on the AllowDirect stream behind every bucket this package opens
// (Get states why each carries it), read here with its KV-Operation header (kvOperationHeader).
// So the grant that lets a process Get a key lets it read this (natsgrant.KVWrite holds
// $JS.API.DIRECT.GET.KV_<bucket>.> beside the bucket's writes). A
// handle whose client reads by stream message gets (WithStreamMessageReads, an edge listener's,
// whose grant holds no direct get) reads the marker as its Get reads the key, with a stream
// message get, `$JS.API.STREAM.MSG.GET.KV_<bucket>`, which carries the same header. Either goes
// out on the connection the handle's jetstream context holds, the one BoundedOn watches; it
// waits the handle's client's request wait (jetStreamWait): RequestTimeout, the MaxWait the
// listener and Dispatch open their legacy handles with, unless a test set WithRequestWait. A
// value that read finds was stored after Get answered none, and answers revision 0, so the write
// is refused over it and its caller reads again; a marker stored between the two reads names a key
// that holds no value either way, so the write lands over that marker. With ENVOY_NATS_REPLICAS
// above 1 a copy one write behind can answer either read, as it can answer Get: a write at the
// older revision it answers is refused, and its caller reads again.
func (kv KeyValue) GetLatest(key string) (LatestEntry, error) {
	entry, err := kv.Get(key)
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

// newestMarker is the revision of key's newest entry where that is a delete or purge marker, and 0
// where it is a value or the bucket holds no entry for key (GetLatest).
func (kv KeyValue) newestMarker(key string) (uint64, error) {
	opts := []nats.JSOpt{nats.MaxWait(kv.owner.jetStreamWait())}
	if kv.owner == nil || !kv.owner.streamMessageReads {
		opts = append(opts, nats.DirectGet())
	}
	message, marker, err := kv.newestMessage(key, opts...)
	switch {
	case errors.Is(err, nats.ErrMsgNotFound):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("read the newest entry of key %s of KV bucket %s: %w", key, kv.Bucket(), err)
	case marker:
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
// 2 s (TestAReadThroughBoundedOnWaitsForNoOtherClientsHeldHandshake). The cost is
// BoundedOnConnection's: a drop or a reconnect after call sent its request and before the watch
// took the connection's life and its reconnect count is not seen, and call is then waited for
// until ctx ends, or, under a ctx that can never end, until its own MaxWait.
func BoundedOn[T any](ctx context.Context, kv KeyValue, call func() (T, error)) (T, bool, error) {
	conn := kv.Conn()
	if conn == nil {
		return Bounded(ctx, nil, call)
	}
	if ctx.Done() != nil {
		var zero T
		if err := awaitConnectedFor(ctx, conn); err != nil {
			return zero, false, onHandle(err, conn)
		}
		if ctx.Err() != nil {
			return zero, false, endedUnsent(ctx, conn)
		}
	}
	value, answered, err := boundedBeside(ctx, func() *slog.Logger { return loggerOwning(conn) }, func() connWatch {
		// A connection no client serves with gets the zero watch, which follows none.
		watch, _ := watchOwnedConnection(conn)
		return watch
	}, call)
	return value, answered, onHandle(err, conn)
}

// awaitConnectedFor is BoundedOn's wait for conn before its call: awaitConnected's, except for a
// call made under a context its caller marks as made under a lock (WithLockHeld) on a connection a
// client owns (clientOwning), which waits as that client's requests do (connForRequest): a
// connection that is down answers the loss at once, unsent, naming that client, and a stopped
// client's answers nats.ErrConnectionClosed (closedIfStopped). A connection no client owns is
// waited for as awaitConnected waits, since no client of this process dials its replacement.
func awaitConnectedFor(ctx context.Context, conn *nats.Conn) error {
	if LockHeld(ctx) {
		if owner := clientOwning(conn); owner != nil {
			return closedIfStopped(owner.connForRequest(ctx))
		}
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
// lock. The cost is the order of the watch and the send: a drop or a reconnect after call sent its
// request and before the watch took the life and the count is not seen, and the call is then
// waited for until ctx ends, as Bounded waits. That window is the time from the send to the
// watch's read, which only nats.go's lock stretches. The one caller, roles.Buckets, hands it
// within's ctx: readTimeout (2 s) from the read's start, or the caller's own deadline when that is
// sooner (Dispatch's outbox resolving a role's holder, roles.ResolveHolder: one such read of the
// claim and one of the holder's session). So a loss missed that way costs one read at most 2 s,
// where a loss seen costs it the wait for the connection to be back.
func BoundedOnConnection[T any](ctx context.Context, client *Client, call func() (T, error)) (T, bool, error) {
	if ctx.Done() != nil && client.Connection() != nil {
		if err := client.connForRequest(ctx); err != nil {
			var zero T
			return zero, false, closedIfStopped(err)
		}
	}
	return boundedBeside(ctx, client.log, client.watchConnection, call)
}

// boundedBeside is the wait of BoundedOn and BoundedOnConnection: call starts at once on a
// goroutine of its own, watch, which reads nats.go's state, runs on another, and the wait ends at
// the first of call's answer, ctx's end and the loss of the connection the watch follows, which
// connWatch.bound reads on a third. An answer ready when ctx ends or the loss is seen wins over
// both, as one ready when ctx ends wins in Bounded: a select chooses at random among the cases
// that are ready, so the answer is read once more before either ends the wait. ctx wins over a
// loss seen at the same moment, and the abandoned call runs on to its own end, as Bounded's does.
// nats.go's answer for a close or a ForceReconnect of the followed connection once that connection
// was lost (closedUnder), while ctx runs, is the loss too, unanswered: nats.go gives it in the
// same hold of its connection lock in which it reports the event, so the answer and the life's end
// come at about the same moment, in either order, and the server may have taken the call. Such an
// answer can also come before the watch has read the connection, the watch's goroutine being
// scheduled late, and a watch not taken yet follows nothing: so an answer of that kind
// (closeAnswer) waits for the watch, within ctx, before it is read.
// A watch on no connection follows none, and call is then waited for as Bounded waits.
//
// A panic in call reaches the caller as a panic of its own while the caller still waits, so a
// caller that recovers a panic in its call still does when call runs on a goroutine of its own:
// cistore's KV calls (kvCall), whose bucket calls run here, fail their batch on it rather than end
// the process. The panic reaches the caller with the stack of call's goroutine at the panic, which
// the caller's own trace does not show: the wait logs that stack at ERROR, then panics again with
// the value call panicked with, so a caller that recovers it reads the value it always read. A call
// that waits in turn, as a watched KV call inside BoundedOn's call does (watchedRequest), passes a
// panic through both waits, and each wait logs the stack it sees. Once the wait has ended without
// call's answer (ctx's end or the loss), a panic in call is a panic of call's own goroutine, as it
// is for any goroutine, and ends the process.
//
// An answer that is ctx's end alone, once ctx has ended, is no answer (answered, endedOnly): it
// is the answer of a call handed ctx, which ends with ctx's error at the moment the wait's own
// case for ctx's end becomes ready, so the select can take either. The wait answers false with
// ctx's error for both, as when it sees ctx end first, so its caller's refusal reads the same
// either way (store.Registry's claim read from the stream's leader, roleClaimToWrite). An answer
// that carries a cause or a class of its own beside ctx's error is an answer, as any other is.
//
// call runs as Bounded's does (startBounded), so a panic in it reaches the caller as one in
// Bounded's call does, its stack logged to log's logger.
func boundedBeside[T any](ctx context.Context, log func() *slog.Logger, watch func() connWatch, call func() (T, error)) (T, bool, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, false, err
	}
	watches := make(chan connWatch, 1)
	go func() { watches <- watch() }()
	// pending is where the watch is taken from, and nil once it has been: a select on it is then
	// never ready.
	pending := (<-chan connWatch)(watches)
	run := startBounded(call)
	// lost stays nil, and so never ready, until the watch is taken on a connection, which followed
	// then holds.
	var lost <-chan struct{}
	var followed connWatch
	stop := func() {}
	defer func() { stop() }()
	// answered is call's own answer, but for ctx's end alone once ctx has ended (endedOnly), which
	// is ctx's end, and for nats.go's answer for a close of the followed connection once that
	// connection was lost (closedUnder), which is the loss, unanswered: the server may have taken
	// the call. A close answer that came before the watch was taken waits for it within ctx, so
	// closedUnder reads the connection the call went out on. An inner call's loss is returned as it
	// is. A panic of call's panics again in the caller (boundedAnswer.raise).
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
			case followed = <-pending:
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
			if taken.conn == nil {
				continue
			}
			var bounded context.Context
			bounded, stop = taken.bound(ctx)
			followed, lost = taken, bounded.Done()
		case <-lost:
			if got, ok := run.ready(); ok {
				return answered(got)
			}
			// bounded ends with ctx too, and ctx wins over a loss seen at the same moment.
			err := ctx.Err()
			if err == nil {
				err = jetStreamCallLost(followed.client, nil)
			}
			return zero, false, run.leave(log, err)
		}
	}
}

// wordsOnly is the type of fmt.Errorf's error for a format with one %w: an error that adds words
// to the one error it wraps, and no cause, class or type of its own.
var wordsOnly = reflect.TypeOf(fmt.Errorf("%w", context.Canceled))

// endedOnly reports whether err is ended, the error a ctx ended with, and nothing else: ended
// itself, or ended under words alone (wordsOnly), such as the leader read's `read key <key> of KV
// bucket <bucket> from its stream's leader: context deadline exceeded`. An error that carries
// anything beside ended is not: another cause (fmt.Errorf with two %w, errors.Join,
// reconnectingSend, reconnectWaitEnded's ErrReconnecting beside ctx's error), a type a caller can
// read with errors.As, or an end at another error.
func endedOnly(err, ended error) bool {
	for err != ended {
		if reflect.TypeOf(err) != wordsOnly {
			return false
		}
		err = errors.Unwrap(err)
	}
	return true
}

// RequestOnConnection makes request, a JetStream request on client's connection that waits on the
// context it is handed (a nats.Context option of the legacy JetStream context), and answers
// request's own answer, ctx's error when ctx ends first, and an error wrapping
// ErrRequestLostWithConnection as soon as the connection is lost before the answer comes (nats.go
// reports it dropped, or it is replaced, closed, or reconnected in place), so a caller that
// retries sends it again on the connection once it is back rather than at the request's deadline.
// The same answer for a close or a ForceReconnect of the connection, once the connection was lost
// (closedUnder), is that loss too; a stopped client's close answers nats.ErrConnectionClosed, and a
// close answer of a JetStream context on a connection the client has replaced stays nats.go's
// (nats.ErrConnectionClosed).
//
// request runs on a goroutine of its own, handed a context that ends with ctx and at the loss.
// RequestOnConnection answers the loss as soon as the watch sees it, or ctx's own error, not the
// loss, when ctx ends first. An answer already waiting in the result channel wins over either end.
// It does not wait for request then: a request handed a context waits for nats.go's connection
// lock once that context ends, to take its reply wait out of nats.go's request map
// (nats.go@v1.55.0 context.go:75-79). nats.go holds that lock through a reconnect's dial and
// handshake, and through a write to a socket whose peer has stopped reading. The request then
// returns on its own once nats.go lets the lock go, and its answer is dropped, so request must not
// change state its caller can then read or reuse. It takes no deadline of its own: a deadline ctx
// carries is request's bound, and a request on a context without one waits the JetStream
// context's MaxWait, as it does without this. A client with no connection hands request ctx
// itself, on the caller's goroutine.
//
// request is made only once client's connection can take it: a request made while nats.go
// reconnects that connection, or while the client replaces a closed one, waits for the connection
// within ctx (Client.ensureConnWithContext) and goes out once it is back, and a ctx that ends in
// that wait sends nothing and answers `bus: NATS is reconnecting` with ctx's error; on a stopped
// client it answers nats.ErrConnectionClosed. A request nats.go refuses while it reconnects the
// connection, which drops between that wait and the send, sent nothing, and is made again the same
// way (sentNothingWhileDown). On a client that answers a request made while its connection is down
// with the loss at once (withLossAtOnce), and under a context its caller marks as made under a
// lock (WithLockHeld), such a request, made at first or again, sends nothing and answers the loss,
// unsent, rather than wait (connForRequest). The watch's read of the connection waits for
// nats.go's connection lock, so it is made within ctx (watchConnectionWithin): a read ctx ends
// first sends nothing and answers as a wait for a reconnecting connection that ctx ended.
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
	}
}

// RequestOnConnectionWithoutWait makes one request under the same pre-send connection watch as
// RequestOnConnection, without its admission wait or retry of a send nats.go refused while
// reconnecting. A caller holding a consumer lease uses it to release that lease at the refusal or
// loss, before waiting for a reconnect outside the lease. The request's native reconnect refusal
// is returned unchanged; a request lost in flight keeps RequestOnConnection's loss error, which
// names the client a retry waits for (Reconnected). A connection already down when the send is
// due, nats.go connecting or reconnecting it (connecting), has no request of this call's in flight
// to lose, so the request follows nothing then and answers what nats.go answers it, its refusal of
// a send while it reconnects among them: RequestOnConnection's loop sends that one again once the
// connection is back (sentNothingWhileDown). A watch whose life ended with that drop would
// otherwise race nats.go's refusal and could answer a request nothing sent as lost in flight, as a
// bus JetStream context's request made while the connection is down can (watchedRequest). A
// request whose connection is up when the send is due follows the watch taken before the send
// hook, so a reconnect or a close since then is the loss. Watch acquisition and the read of the
// connection's status still read nats.go's connection lock within ctx, so this is not a guarantee
// of immediate return while a reconnect handshake holds that lock.
func RequestOnConnectionWithoutWait[T any](ctx context.Context, client *Client, request func(context.Context) (T, error)) (T, error) {
	var zero T
	if client.jetStreamWatchTaken != nil {
		client.jetStreamWatchTaken()
	}
	watch, read := client.watchConnectionWithin(ctx)
	if !read {
		return zero, reconnectWaitEnded(ctx)
	}
	if watch.conn == nil {
		return request(ctx)
	}
	if client.beforeRequestSend != nil {
		client.beforeRequestSend()
	}
	down, read := readWithin(ctx, func() bool { return connecting(watch.conn) })
	if !read {
		return zero, reconnectWaitEnded(ctx)
	}
	if down {
		watch = connWatch{}
	}
	requestCtx, stopWatching := watch.bound(ctx)
	defer stopWatching()
	requestCtx = context.WithValue(requestCtx, watchedRequestKey{}, true)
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
		// A request nats.go refused while it reconnects the connection sent nothing, whatever the
		// watch has seen of the drop since: RequestOnConnection makes it again.
		if sentNothingWhileDown(ctx, got.err) {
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
	// An answer that came with the end wins over it, as one ready at ctx's end or at the loss does
	// in boundedBeside: a select chooses at random among the cases ready.
	select {
	case got := <-answers:
		return answered(got)
	default:
	}
	// ctx wins over a loss seen at the same moment.
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	return zero, jetStreamCallLost(client, nil)
}

// jetStreamCallLost is the answer of a JetStream call waited for by boundedBeside or
// RequestOnConnection that the loss of c's connection cut off, cause being nats.go's own answer
// for it, if any (lostOrClosed): the loss, under the call's name, on a running client, and
// nats.ErrConnectionClosed on a stopped one.
func jetStreamCallLost(c *Client, cause error) error {
	named := c.lostOrClosed(cause, false)
	if !errors.Is(named, ErrRequestLostWithConnection) {
		return named
	}
	return fmt.Errorf("bus: a JetStream call: %w", named)
}

// watchOwnedConnection watches conn through the client that serves with it (clientOwning), and
// reports false when no client does, or when that client serves with another connection by the
// time the watch reads it.
func watchOwnedConnection(conn *nats.Conn) (connWatch, bool) {
	owner := clientOwning(conn)
	if owner == nil {
		return connWatch{}, false
	}
	if owner.jetStreamWatchTaken != nil {
		owner.jetStreamWatchTaken()
	}
	watch := owner.watchConnection()
	if watch.conn != conn {
		return connWatch{}, false
	}
	return watch, true
}

// watchedOn is call, a request a bucket's handle makes on conn (a KeyValue call, its open in
// wrapKeyValue, a KeyWatcher's stop), waited for beside the watch of conn through owner, the
// client that owned conn when the handle was built (watchedRequest), until ctx ends: an answer the
// loss of conn cut off is ErrRequestLostWithConnection at the loss, on a running client, its close
// included (closedUnder), and nats.ErrConnectionClosed on a stopped one. Nothing waits for the
// connection before the send: a call made while nats.go reconnects conn is refused at once, and
// both returns name that refusal ErrReconnecting (Reconnecting), so every call of a bucket's
// handle answers it by that name, a watcher's stop among them, and the named error still unwraps
// to nats.go's refusal. The name is not read from conn's state (namedOn): that read waits for
// nats.go's connection lock through a reconnect's handshake, and a watcher's stop, made under a
// context that never ends, must answer at the loss. A loss that call answers already, a call of
// another place made inside it (an edge listener's stream message reads, namedRequests), is
// returned as it is (boundedBeside). So the watch is taken wherever the call runs, inside
// BoundedOn and BoundedOnConnection too, whose closures carry no context a marker could ride on:
// those read the inner loss as their own, and their answered result does not change. A handle on
// a connection no client owns (owner nil) makes call with no watch.
//
// A handle whose client has replaced conn makes call with no watch, as one whose client serves with
// another connection by the time the watch reads it does (watchOwnedConnection): a client replaces
// only a connection nats.go has closed (ensureConnWithContext). nats.go's answer for that close is
// the loss on a running client and nats.ErrConnectionClosed on a stopped one (lostIfClosed), as at
// a close under the call: unsent when the client had replaced conn before the call, since nats.go
// sends nothing on a closed connection, and sent when the replacement came while the call ran.
// The handle is still on the closed connection, so a caller retries the call once the handle is on
// the client's connection: a store's reconnect hook moves it there (cistore's Rewatch). Each loss
// it answers is marked as a handle's on conn (onHandle), so Reconnected waits for that hook before
// the retry. A caller that keeps the handle meets the same loss at each retry until its own bound
// ends.
func watchedOn[T any](ctx context.Context, owner *Client, conn *nats.Conn, call func() (T, error)) (T, error) {
	if owner == nil || alreadyWatched(ctx) || ctx.Err() != nil {
		value, err := call()
		return value, Reconnecting(err)
	}
	current := clientOwning(conn)
	value, err := watchedBy(namedRequests{conn: conn}, ctx, current, call)
	if closeAnswer(err) && (current != owner || clientOwning(conn) != owner) {
		err = owner.lostIfClosed(err, conn, current != owner)
	}
	return value, Reconnecting(onHandle(err, conn))
}

// watched is call, a request kv makes of its bucket or its stream, as a request waited for beside
// the watch of kv's connection (watchedOn), and otherwise until it answers within its own bound:
// nats.go's MaxWait, or the context call hands it. Every call of kv's that waits on the server's
// answer goes through it, under the server's refusal reads around it (refusedAfterOn, refusedOn),
// so a call the loss cut off is still named a refusal when the server refused it.
func watched[T any](kv KeyValue, call func() (T, error)) func() (T, error) {
	return func() (T, error) { return watchedOn(context.Background(), kv.owner, kv.Conn(), call) }
}

// RefusesRead answers the refusal a Get of key through this handle would answer before anything is
// sent, and nil when a read of key would reach the bucket. It sends nothing itself.
//
// It is for a caller holding a key it got from a scan of the bucket rather than from a read of the
// key: a listing names keys this build may be unable to read, and such a caller holds no refusal to
// classify them by, so it asks this instead and tells a key this build cannot read from an ordinary
// one without a round trip. What it answers is exactly the refusal Get answers before sending, so
// the two cannot drift silently: Get's own check first, then nats.go's key alphabet, which this
// package copies as natsKeyValid because nats.go's keyValid is unexported.
// TestRefusesReadAnswersTheSameRefusalAGetOfTheKeyAnswers is what pins that copy, against the
// refusal a real Get answers.
func (kv KeyValue) RefusesRead(key string) error {
	if err := kv.check(key, getOverhead(kv.Bucket())); err != nil {
		return err
	}
	if !natsKeyValid(key) {
		return invalidKey(key, nats.ErrInvalidKey)
	}
	return nil
}

// RefusesWrite answers the refusal a Put, PutString, Create, Update, CreateWithin, UpdateWithin or
// PutWithin of key through this handle would answer before anything is sent, and nil when a write
// of key would reach the bucket. It sends nothing itself.
//
// It is for a caller that builds a key from text it does not control and must know, before it
// acts, whether this build can ever write that key, rather than meet the refusal partway through
// its writes: the webhook redelivery sweep keys a delivery by the GUID GitHub gave it, and leaves
// out a delivery whose keys the bucket refuses. What it answers is exactly the refusal a write
// answers before sending, so the two cannot drift silently: the writes' own check first (write),
// then nats.go's key alphabet (natsKeyValid), as RefusesRead answers for a read. A write's bound
// is tighter than a read's (watchOverhead against getOverhead), so a key RefusesRead takes may be
// one RefusesWrite refuses. TestRefusesWriteAnswersTheSameRefusalAPutOfTheKeyAnswers is what pins
// it, against the refusal a real Put answers.
func (kv KeyValue) RefusesWrite(key string) error {
	if err := kv.write(key); err != nil {
		return err
	}
	if !natsKeyValid(key) {
		return invalidKey(key, nats.ErrInvalidKey)
	}
	return nil
}

// natsKeyValid copies nats.go's keyValid, which every KV call there runs on
// an exact key, refusing it locally without sending anything: a key is valid when it is not empty,
// neither starts nor ends in a dot, and holds only `-`, `/`, `_`, `=`, `.`, a letter or a digit
// (its `validKeyRe`). The copy exists because keyValid is unexported, so a caller that asks what a
// read or write would be refused for (RefusesRead, RefusesWrite), and the count of a send nats.go
// would refuse before sending anything (countSend), cannot ask nats.go itself.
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

// GetRevision gets key by revision, which names the revision rather than the key in its subject, so
// only nats.go's alphabet check refuses a key here.
func (kv KeyValue) GetRevision(key string, revision uint64) (nats.KeyValueEntry, error) {
	entry, err := refusedAfterOn(kv, kv.revisionSubjects, watched(kv, func() (nats.KeyValueEntry, error) { return kv.legacy.GetRevision(key, revision) }))
	return entry, kvAnswer(key, err)
}

func (kv KeyValue) Put(key string, value []byte) (uint64, error) {
	if err := kv.write(key); err != nil {
		return 0, err
	}
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	revision, err := writtenOn(kv, key, watched(kv, func() (uint64, error) { return kv.legacy.Put(key, value) }))
	return revision, kv.tooLarge(key, len(value), kvAnswer(key, err))
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	revision, err := writtenOn(kv, kv.keySubjects(key), func() (uint64, error) { return kv.legacy.Put(key, value) })
	return revision, kv.tooLarge(key, len(value), kvAnswer(key, err))
=======
	revision, err := writtenOn(kv, kv.keySubjects(key), func() (uint64, error) { return kv.legacy.Put(key, value) })
	return revision, kv.full(kv.tooLarge(key, len(value), kvAnswer(key, err)))
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
}

func (kv KeyValue) PutString(key string, value string) (uint64, error) {
	if err := kv.write(key); err != nil {
		return 0, err
	}
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	revision, err := writtenOn(kv, key, watched(kv, func() (uint64, error) { return kv.legacy.PutString(key, value) }))
	return revision, kv.tooLarge(key, len(value), kvAnswer(key, err))
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	revision, err := writtenOn(kv, kv.keySubjects(key), func() (uint64, error) { return kv.legacy.PutString(key, value) })
	return revision, kv.tooLarge(key, len(value), kvAnswer(key, err))
=======
	revision, err := writtenOn(kv, kv.keySubjects(key), func() (uint64, error) { return kv.legacy.PutString(key, value) })
	return revision, kv.full(kv.tooLarge(key, len(value), kvAnswer(key, err)))
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
}

// Create writes value under key when the bucket holds no value for it. A key whose newest entry is
// a delete or purge marker holds none: nats.go's Create, refused over the marker, reads the key
// again and updates at the marker's revision (nats.go@v1.55.0 kv.go:729-739). So it is the write
// of a caller to which a deleted key is a key never written - a spent DPoP proof - and not of one
// whose write must land only over the entry a read of its own found: such a caller reads with
// GetLatest and writes with Update at the revision that read answered, 0 for no entry at all.
// A handle counting sends (CountingSends) makes the create itself (legacyCreateOverMarker), so
// that over a marker the update over it is a send of its own, counted where it is sent; a handle
// that counts nothing keeps its legacy handle's Create.
func (kv KeyValue) Create(key string, value []byte) (uint64, error) {
	if err := kv.write(key); err != nil {
		return 0, err
	}
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	create := func() (uint64, error) { return kv.legacy.Create(key, value) }
	if kv.sends != nil {
		create = func() (uint64, error) { return kv.legacyCreateOverMarker(key, value) }
	}
	revision, err := writtenOn(kv, key, watched(kv, create))
	return revision, kv.tooLarge(key, len(value), kvAnswer(key, err))
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	revision, err := writtenOn(kv, kv.keySubjects(key), func() (uint64, error) { return kv.legacy.Create(key, value) })
	return revision, kv.tooLarge(key, len(value), kvAnswer(key, err))
=======
	revision, err := writtenOn(kv, kv.keySubjects(key), func() (uint64, error) { return kv.legacy.Create(key, value) })
	return revision, kv.full(kv.tooLarge(key, len(value), kvAnswer(key, err)))
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
}

// legacyCreateOverMarker is the legacy handle's Create made of its own two writes: an Update at
// revision 0 and, when the stream refuses it, an Update over the key's delete or purge marker at
// the marker's revision (newestMarker, which reads it as GetLatest does), the second counted on the
// handle's series where it is sent (countSend). A key whose newest entry is a live value is refused
// with nats.ErrKeyExists beside the stream's answer, as nats.go's Create refuses it.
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

// Update writes value under key only while the key's newest entry is the one at revision last, a
// delete or purge marker's included, and at last 0 only while the key has no entry at all
// (nats.go's update sends Nats-Expected-Last-Subject-Sequence for every revision, 0 included,
// kv.go:784-804). A refusal matches nats.ErrKeyExists whichever wrong-last-sequence answer the
// stream sent: nats.go wraps both in nats.ErrKeyRevisionMismatch (kv.go:766-773), and a single
// server's (10071) matches nats.ErrKeyExists by its code, while a clustered stream's answer for a
// key a write to which is still in process (10164) does not, so it is wrapped here as nats.go's
// Create wraps it (kv.go:741-750).
func (kv KeyValue) Update(key string, value []byte, last uint64) (uint64, error) {
	if err := kv.write(key); err != nil {
		return 0, err
	}
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	revision, err := writtenOn(kv, key, watched(kv, func() (uint64, error) { return kv.legacy.Update(key, value, last) }))
	return revision, kv.tooLarge(key, len(value), kvAnswer(key, existsOnMismatch(err)))
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	revision, err := writtenOn(kv, kv.keySubjects(key), func() (uint64, error) { return kv.legacy.Update(key, value, last) })
	return revision, kv.tooLarge(key, len(value), kvAnswer(key, existsOnMismatch(err)))
=======
	revision, err := writtenOn(kv, kv.keySubjects(key), func() (uint64, error) { return kv.legacy.Update(key, value, last) })
	return revision, kv.full(kv.tooLarge(key, len(value), kvAnswer(key, existsOnMismatch(err))))
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
}

// existsOnMismatch is an Update's refusal matching nats.ErrKeyExists whichever wrong-last-sequence
// code the stream sent (Update).
func existsOnMismatch(err error) error {
	if errors.Is(err, nats.ErrKeyRevisionMismatch) && !errors.Is(err, nats.ErrKeyExists) {
		return fmt.Errorf("%w: %w", err, nats.ErrKeyExists)
	}
	return err
}

// GetWithin is Get under ctx: the same read of key's latest value, made through the bucket's
// jetstream handle, whose calls take a context, where Get's goes through the legacy handle, whose
// calls take none and wait out its JetStream MaxWait on the wall clock. So the read ends with ctx,
// and a caller that bounds each of its calls on a clock of its own hands that bound in, shown to
// nats.go as a deadline it can read (clock.WithShownTimeout): the jetstream handle bounds a call
// whose context reports none by the owning client's request wait (wrapKeyValue), on the wall
// clock. A ctx that has ended sends nothing, and one that ends first is the read's error,
// context.DeadlineExceeded or context.Canceled, which a refusal the server reported for the read
// replaces (refusedAfterOn).
//
// Everything else is Get's: the key's check before anything is sent, and the answer in Get's
// vocabulary (legacyAnswer), a key the bucket does not hold, or whose newest entry is a delete or
// purge marker, being nats.ErrKeyNotFound. A handle that reads every key from the stream's leader
// (readsFromLeader, an edge listener's) reads it so here too, under ctx (GetFromLeader): the
// jetstream handle, built from the stream's AllowDirect, would send a direct get, which that
// listener's grant does not hold.
func (kv KeyValue) GetWithin(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	if kv.readsFromLeader() {
		return kv.GetFromLeader(ctx, key)
	}
	if err := kv.check(key, getOverhead(kv.Bucket())); err != nil {
		return nil, err
	}
	entry, err := refusedAfterOn(kv, kv.getSubjects(key), func() (jetstream.KeyValueEntry, error) {
		return watchedOn(ctx, kv.owner, kv.Conn(), func() (jetstream.KeyValueEntry, error) { return kv.watch.Get(ctx, key) })
	})
	if err != nil {
		return nil, kvAnswer(key, legacyAnswer(err))
	}
	return jetstreamEntry{entry}, nil
}

// CreateWithin is Create under ctx, made through the bucket's jetstream handle as GetWithin is
// Get's: the jetstream package's Create is the legacy one's, a write at revision 0 and, when the
// stream refuses it, a read of the key and a write over its delete or purge marker at the
// marker's revision (nats.go@v1.55.0 jetstream/kv.go:1063-1094), and each of its requests ends
// with ctx: noStreamMargin before ctx's deadline, or when ctx is canceled, and a create no stream
// took is sent again within that bound and the handle's noStreamWait (writtenWithin). Its checks and
// answers are Create's: the write bound on key, a value the bus refuses for its size named
// ErrTooLarge (tooLarge), and a key holding a live value refused with nats.ErrKeyExists under
// either wrong-last-sequence code, 10071 or 10164 (legacyAnswer), which IsCASConflict reads. A
// handle that reads every key from the stream's leader (readsFromLeader) reads the marker from
// the leader instead (newestMarkerWithin), as its legacy Create does (streamMessageReads.Create).
// A handle counting sends (CountingSends) makes the create itself (createOverMarker), as a handle
// that reads from the leader always does, so that over a delete or purge marker the update over
// the marker is a send of its own, counted where it is sent; a handle that counts nothing and reads
// directly keeps the jetstream package's Create.
func (kv KeyValue) CreateWithin(ctx context.Context, key string, value []byte) (uint64, error) {
	if err := kv.write(key); err != nil {
		return 0, err
	}
	create := func(sends context.Context) (uint64, error) {
		return watchedOn(sends, kv.owner, kv.Conn(), func() (uint64, error) { return kv.watch.Create(sends, key, value) })
	}
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	if kv.readsFromLeader() || kv.sends != nil {
		create = func(sends context.Context) (uint64, error) { return kv.createOverMarker(sends, key, value) }
	}
	revision, err := writtenWithin(kv, ctx, key, create)
	return revision, kv.tooLarge(key, len(value), kvAnswer(key, legacyAnswer(err)))
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	revision, err := writtenWithin(kv, ctx, kv.keySubjects(key), create)
	return revision, kv.tooLarge(key, len(value), kvAnswer(key, legacyAnswer(err)))
=======
	revision, err := writtenWithin(kv, ctx, kv.keySubjects(key), create)
	return revision, kv.full(kv.tooLarge(key, len(value), kvAnswer(key, legacyAnswer(err))))
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
}

// createOverMarker is the jetstream handle's Create under ctx, made of its own two writes: a write
// at revision 0 and, when the stream refuses it, a write over the key's delete or purge marker at
// the marker's revision (newestMarkerWithin). Each is a bucket write, so the second is counted on
// the handle's series where it is sent, under the check writtenWithin makes of the first: only
// while ctx has not ended (countSend). A key whose newest message is a live value is refused with
// jetstream.ErrKeyExists beside the stream's wrong-last-sequence answer, as that Create refuses it.
// Each write is waited for beside the watch of its connection (watchedOn); the marker read is the
// leader read's own, which a read the server holds ends with ctx, and the Create then answers the
// first write's refusal. A watch around the whole Create would end at ctx too, with ctx's error,
// ahead of that answer.
func (kv KeyValue) createOverMarker(ctx context.Context, key string, value []byte) (uint64, error) {
	update := func(last uint64) (uint64, error) {
		return watchedOn(ctx, kv.owner, kv.Conn(), func() (uint64, error) { return kv.watch.Update(ctx, key, value, last) })
	}
	revision, err := update(0)
	if err == nil {
		return revision, nil
	}
	if marker, readErr := kv.newestMarkerWithin(ctx, key); readErr == nil && marker > 0 {
		if ctx.Err() == nil {
			kv.countSend(key)
		}
		return update(marker)
	}
	// The jetstream package's Update names either wrong-last-sequence code its revision mismatch.
	if errors.Is(err, jetstream.ErrKeyRevisionMismatch) {
		return 0, fmt.Errorf("%w: %w", err, jetstream.ErrKeyExists)
	}
	return 0, err
}

// newestMarkerWithin is the revision of key's newest message where that is a delete or purge
// marker, and 0 where it is a value, read under ctx: from the stream's leader on a handle that
// reads every key there (NewestFromLeader), never with a direct get, and on any other with the
// direct get by subject the jetstream package's Create sends (newestMessage).
func (kv KeyValue) newestMarkerWithin(ctx context.Context, key string) (uint64, error) {
	if kv.readsFromLeader() {
		newest, err := kv.NewestFromLeader(ctx, key)
		if err != nil || newest.Operation() == nats.KeyValuePut {
			return 0, err
		}
		return newest.Revision(), nil
	}
	message, marker, err := kv.newestMessage(key, nats.DirectGet(), nats.Context(ctx))
	if err != nil || !marker {
		return 0, err
	}
	return message.Sequence, nil
}

// UpdateWithin is Update under ctx, made through the bucket's jetstream handle as GetWithin is
// Get's: a write of value under key only while the key's newest entry is the one at revision last,
// and at last 0 only while the key has no entry at all (the jetstream package's Update sends
// Nats-Expected-Last-Subject-Sequence for every revision, 0 included, as the legacy one does),
// sent again while no stream takes it within ctx and the handle's noStreamWait, each send under a
// context that ends noStreamMargin before ctx's deadline (writtenWithin). Its checks and answers are
// Update's: the write bound on key, a value the bus refuses for its size named ErrTooLarge, and a
// refusal matching nats.ErrKeyExists and nats.ErrKeyRevisionMismatch whichever wrong-last-sequence
// code the stream sent.
func (kv KeyValue) UpdateWithin(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	if err := kv.write(key); err != nil {
		return 0, err
	}
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	revision, err := writtenWithin(kv, ctx, key, func(sends context.Context) (uint64, error) {
		return watchedOn(sends, kv.owner, kv.Conn(), func() (uint64, error) { return kv.watch.Update(sends, key, value, last) })
	})
	return revision, kv.tooLarge(key, len(value), kvAnswer(key, existsOnMismatch(legacyAnswer(err))))
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	revision, err := writtenWithin(kv, ctx, kv.keySubjects(key), func(sends context.Context) (uint64, error) { return kv.watch.Update(sends, key, value, last) })
	return revision, kv.tooLarge(key, len(value), kvAnswer(key, existsOnMismatch(legacyAnswer(err))))
=======
	revision, err := writtenWithin(kv, ctx, kv.keySubjects(key), func(sends context.Context) (uint64, error) { return kv.watch.Update(sends, key, value, last) })
	return revision, kv.full(kv.tooLarge(key, len(value), kvAnswer(key, existsOnMismatch(legacyAnswer(err)))))
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
}

// PutWithin is Put under ctx, made through the bucket's jetstream handle as GetWithin is Get's: a
// write of value under key whatever the key holds, held to the write bound, and a value the bus
// refuses for its size named ErrTooLarge (tooLarge). A put no stream took is sent again within
// ctx and the handle's noStreamWait, each send under a context that ends noStreamMargin before
// ctx's deadline (writtenWithin).
func (kv KeyValue) PutWithin(ctx context.Context, key string, value []byte) (uint64, error) {
	if err := kv.write(key); err != nil {
		return 0, err
	}
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	revision, err := writtenWithin(kv, ctx, key, func(sends context.Context) (uint64, error) {
		return watchedOn(sends, kv.owner, kv.Conn(), func() (uint64, error) { return kv.watch.Put(sends, key, value) })
	})
	return revision, kv.tooLarge(key, len(value), kvAnswer(key, legacyAnswer(err)))
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	revision, err := writtenWithin(kv, ctx, kv.keySubjects(key), func(sends context.Context) (uint64, error) { return kv.watch.Put(sends, key, value) })
	return revision, kv.tooLarge(key, len(value), kvAnswer(key, legacyAnswer(err)))
=======
	revision, err := writtenWithin(kv, ctx, kv.keySubjects(key), func(sends context.Context) (uint64, error) { return kv.watch.Put(sends, key, value) })
	return revision, kv.full(kv.tooLarge(key, len(value), kvAnswer(key, legacyAnswer(err))))
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
}

// readsFromLeader reports whether kv's legacy handle states that it reads every key from the
// stream's leader (statedReads): an edge listener's (streamMessageReads, WithStreamMessageReads),
// whose grant holds no direct get. The jetstream handle sends each read of a key of an AllowDirect
// bucket as a direct get, so a call through it that reads a key (GetWithin, CreateWithin) reads
// from the leader on such a handle. It is a type assertion, so a read pays nothing for it.
func (kv KeyValue) readsFromLeader() bool {
	stated, ok := kv.legacy.(statedReads)
	return ok && !stated.readsDirectly()
}

// jetstreamEntry is an entry the bucket's jetstream handle read, as the nats.KeyValueEntry the
// legacy handle's Get answers: the same bucket, key, value, revision, time and delta, and its
// operation in the legacy package's type, whose values are the jetstream package's
// (nats.go@v1.55.0 kv.go:309-315, jetstream/kv.go:455-470).
type jetstreamEntry struct{ jetstream.KeyValueEntry }

var _ nats.KeyValueEntry = jetstreamEntry{}

func (e jetstreamEntry) Operation() nats.KeyValueOp {
	return nats.KeyValueOp(e.KeyValueEntry.Operation())
}

// legacyAnswers are the jetstream package's errors for a call on a key that a caller of the legacy
// handle matches under the legacy package's names, each beside that name.
var legacyAnswers = [...]struct{ jetstream, legacy error }{
	{jetstream.ErrKeyNotFound, nats.ErrKeyNotFound},
	{jetstream.ErrKeyExists, nats.ErrKeyExists},
	{jetstream.ErrKeyRevisionMismatch, nats.ErrKeyRevisionMismatch},
}

// legacyAnswer is err, the answer of a call through the bucket's jetstream handle, as it matches
// the errors a caller of the legacy handle's calls matches: nats.ErrKeyNotFound for a key the
// bucket does not hold, nats.ErrKeyExists for a create over a live value, which the jetstream
// package names under either wrong-last-sequence code, nats.ErrKeyRevisionMismatch for an update
// at another revision, and, for an answer the server sent (a *jetstream.APIError), a *nats.APIError
// with the same status, code and description, so errors.As reads it and nats.ErrKeyExists (10071),
// IsCASConflict (10071 and 10164) and tooLarge (10054) match it by its code. Its text is err's own,
// which spells each of them as the legacy handle's answer does, and err stays in the chain, so a
// caller that reads the jetstream package's error still finds it. Any other err - nil, a context's
// end, a send the connection refused (Reconnecting), a key outside nats.go's alphabet
// (invalidKey), a value past the server's max payload (nats.ErrMaxPayload, which the connection
// answers on either handle) - is returned as it is.
func legacyAnswer(err error) error {
	if err == nil {
		return nil
	}
	errs := []error{err}
	// Place the server's API error before any sentinel: nats.ErrKeyExists unwraps to a bare
	// 10071 *nats.APIError with no description, so putting it first would hide the server's
	// code (such as 10164) and description from errors.As.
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

// legacyNamed is an answer of the jetstream handle, errs[0], beside the legacy errors it is
// (legacyAnswer): its text is the answer's own, and it unwraps to every one of them.
type legacyNamed struct{ errs []error }

func (e legacyNamed) Error() string   { return e.errs[0].Error() }
func (e legacyNamed) Unwrap() []error { return e.errs }

// IsCASConflict reports whether err is JetStream's refusal of a conditional write over a record
// another write moved, as opposed to a transport or storage failure: a Create of a key that is
// there, an Update, Delete or Purge at a revision that is no longer the key's last
// (nats.LastRevision), or a publish whose expected last sequence for its subject did not match
// (PublishCursorAt). JetStream answers each with wrong last sequence, error 10071; the leader of a
// stream of more than one copy answers 10164 instead to a write that meets another write of the
// same subject still being replicated (nats-server's checkMsgHeadersPreClusteredProposal), which
// is how a loser of a race on a replicated bucket is answered when it reaches the leader before the
// winner has landed. nats.go v1.55.0 names a Create's conflict nats.ErrKeyExists and an Update's,
// Delete's or Purge's nats.ErrKeyRevisionMismatch, under either code, but nats.ErrKeyExists itself
// matches an error by its code, 10071 alone: a lost Delete or Purge on a replicated bucket is not
// nats.ErrKeyExists. This package's Update is the exception: it wraps its refusal in
// nats.ErrKeyExists whichever code the stream sent (Update). A conflict is therefore asked of this
// and never of nats.ErrKeyExists. A publish's 10164 nats.go names nothing, so it is matched by its
// code.
func IsCASConflict(err error) bool {
	return errors.Is(err, nats.ErrKeyExists) || errors.Is(err, nats.ErrKeyRevisionMismatch) || errors.Is(err, wrongLastSequenceReplicated)
}

// wrongLastSequenceReplicated is JetStream's wrong last sequence as the leader of a replicated
// stream answers a write that met another write of its subject still being replicated: error
// 10164, which nats.APIError's Is matches by code.
var wrongLastSequenceReplicated = &nats.APIError{Code: 400, ErrorCode: nats.JSErrCodeStreamWrongLastSequenceConstant}

func (kv KeyValue) Delete(key string, opts ...nats.DeleteOpt) error {
	if err := kv.deleteCheck(key); err != nil {
		return err
	}
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	_, err := writtenOn(kv, key, watched(kv, func() (struct{}, error) { return struct{}{}, kv.legacy.Delete(key, opts...) }))
	return kvAnswer(key, err)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	_, err := writtenOn(kv, kv.keySubjects(key), func() (struct{}, error) { return struct{}{}, kv.legacy.Delete(key, opts...) })
	return kvAnswer(key, err)
=======
	_, err := writtenOn(kv, kv.keySubjects(key), func() (struct{}, error) { return struct{}{}, kv.legacy.Delete(key, opts...) })
	return kv.full(kvAnswer(key, err))
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
}

// DeleteWithin is Delete under ctx, made through the bucket's jetstream handle as GetWithin is
// Get's: the key's check Delete makes before anything is sent, then a delete marker written under
// key, sent again while no stream takes it within ctx and the handle's noStreamWait, each send
// under a context that ends noStreamMargin before ctx's deadline, and at once when ctx is canceled
// (writtenWithin). Its answer is Delete's (kvAnswer, legacyAnswer). It takes the jetstream
// package's delete options, which the jetstream handle reads, since a nats.DeleteOpt cannot be read
// outside nats.go to build them, and a caller uses it in one of two forms:
//
//   - DeleteWithin(ctx, key) deletes key whatever it holds, as Delete(key) does;
//   - DeleteWithin(ctx, key, jetstream.LastRevision(revision)) deletes key only while its newest
//     entry is still the one at revision, as Delete(key, nats.LastRevision(revision)) does. A
//     delete the bucket refuses at that revision is a compare-and-swap conflict under either
//     wrong-last-sequence code, 10071 or 10164, which IsCASConflict reads (legacyAnswer). It
//     makes no second delete: a caller that may meet a record the server wrote deletes with
//     DeleteAt, which sends each of its deletes through this form.
func (kv KeyValue) DeleteWithin(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	if err := kv.check(key, putOverhead(kv.Bucket())); err != nil {
		return err
	}
	_, err := writtenWithin(kv, ctx, key, func(sends context.Context) (struct{}, error) {
		return watchedOn(sends, kv.owner, kv.Conn(), func() (struct{}, error) {
			return struct{}{}, kv.watch.Delete(sends, key, opts...)
		})
	})
	return kv.full(kvAnswer(key, legacyAnswer(err)))
}

// ReadStored is key's newest record, read by a direct get and read again from the stream's leader
// (GetFromLeader) when readable refuses its value. A value that is no record of key can be a copy
// the server stored from another key's record, which carries its source's Nats-Sequence header
// ahead of its own, so the revision a direct get reports for it is the source's, and a write or a
// delete fenced on that revision is refused at every attempt; the leader's read reports the
// sequence the value is really stored at. A nil readable takes every value, and so never reads
// the leader. Its errors are Get's, and GetFromLeader's for the second read, whose answer is
// returned whether readable takes it or not.
func (kv KeyValue) ReadStored(ctx context.Context, key string, readable func(value []byte) bool) (nats.KeyValueEntry, error) {
	entry, err := kv.Get(key)
	if err != nil || readable == nil || readable(entry.Value()) {
		return entry, err
	}
	return kv.GetFromLeader(ctx, key)
}

// Sent counts the bucket writes and deletes a handle sends (CountingSends): one Inc for each send,
// the first send of each call and each send again of a write or delete no stream took, which adds
// no label of its own, so the series the caller passes carries the labels it counts under. A send
// whose context has already ended counts nothing, since nats.go returns that end before it
// publishes, and a context that ends between the handle's check of it and nats.go's own is the
// one send of an ended context counted that does not go out (countSend). A nil Sent counts
// nothing. internal/kvchunk names this type as its own Sent, so one value counts the writes of
// both packages.
type Sent interface {
	Inc(labels ...[2]string)
}

// CountingSends is kv with every write and delete it sends counted on sent, one Inc for each send
// the moment it goes out (writtenOn, writtenWithin): the first send of each call and each send
// again of one no stream took, whether or not its answer comes and whether or not the bucket takes
// it. A create over a delete or purge marker sends two bucket writes (CreateWithin, Create): the
// create at revision 0 the stream refuses and the update at the marker's revision, each counted
// where it is sent. The resends nats.go makes inside one publish when no stream answers reach no
// stream and stay one count. A send whose context has already ended counts nothing, since nats.go
// returns that end before it publishes (writtenWithin); a context that ends between the handle's
// check of it and nats.go's own is the one send of an ended context counted that does not go out.
// A send nats.go refuses before it publishes because the connection is closed, draining or
// reconnecting (the client keeps no reconnect buffer) is counted, and its error is the call's. A
// call whose key the handle refuses before sending anything sends nothing and counts nothing: the
// handle's own check, which each call makes before it sends, and nats.go's key alphabet
// (countSend). A nil sent counts nothing. Reads through the handle count nothing, the leader reads
// of DeleteAtRead and DeleteAt and the marker read of a create among them.
func (kv KeyValue) CountingSends(sent Sent) KeyValue {
	kv.sends = sent
	return kv
}

// DeleteAtRead deletes key at the revision the stream's leader reports for it (ReadFromLeader), so
// a write that lands in between is kept, and answers what it deleted as the leader classified it
// (LeaderEntry): a writer's put (LeaderPut) with the revision the delete was fenced on and the value,
// which a caller reads to remove what that value named (store's interest record chunks); a put the
// server wrote (LeaderServerWritten) with the sequence it was deleted at and no value, since a
// message no writer stored names nothing a caller removes; and the zero LeaderEntry when it deleted
// nothing it read. The read is the leader's and never a direct get: on a replicated bucket a direct
// get is answered by any copy near enough to current (Get), and a copy that has not applied the
// registration made a moment ago answers that the key is absent, so the delete a session's stop asks
// for would be dropped and its record kept until it expires. The leader holds every write the bucket
// took. It reports a record the server wrote, which a direct get can report at another stream's
// sequence, at the sequence it is stored at, so it is deleted there like any other record. A delete
// the bucket refuses at that revision is a write that landed between the read and the delete, and
// the refusal stands, that writer's record kept (DeleteAt), unless DeleteAt's own leader read finds
// a record the server wrote since, which it deletes and this answers as LeaderServerWritten. If
// DeleteAt's leader read fails, DeleteAtRead returns that read's error rather than the refusal. A
// writer's put the leader answers can still be no record of key - a writer of the bucket can store
// a copy of another key's value under it, another session's manifest among them - so a caller acts
// on the value only behind a guard of its own (store's deleteInterest deletes chunks only for a
// cached row of the same generation; session's Delete reads only the revision).
//
// A key the read finds missing, or holding a delete or purge marker, is deleted at no revision at
// all, which fences nothing: nats.go sends no expected-last-subject-sequence header for revision
// 0, so that delete would take whatever the bucket holds, and a write that landed between the read
// and it - a registration storing the row this delete read none of - would be deleted whole. So no
// delete is made for it: the answer is the zero LeaderEntry, and there is nothing there to remove.
//
// A key it may not read (ErrRefused) it may not write either, since a write is held to the longest
// bound and nats.go refuses a key outside its alphabet everywhere, so nothing can land in between:
// that key is deleted at no revision, answered as the zero LeaderEntry, which removes a key an
// earlier build stored past the write bound, and a key outside the alphabet is refused by the delete
// too.
//
// Every delete it makes goes under ctx: the one after a refused read is DeleteWithin's unfenced
// form, DeleteWithin(ctx, key), and the rest are DeleteAt's, so none of it is sent once ctx is
// canceled, nor after ctx's deadline while the lag of a deadline's timer stays under
// noStreamMargin (writtenWithin).
//
// Each delete it sends goes through kv itself, so a handle counting sends (CountingSends) counts
// each send of it on the handle's own series the moment it goes out, each send again of a delete
// no stream took included, whether or not its answer comes and whether or not the bucket takes it,
// and a key the handle refuses before sending anything counts nothing: a caller counts with
// kv.CountingSends(sent).DeleteAtRead(ctx, key). A key the read finds missing or holding a marker
// sends no delete and counts none; a key the read refuses counts the delete at no revision that
// removes it; and DeleteAt counts its own (DeleteAt). The leader read counts nothing.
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
		// DeleteAt's fallback took a record the server wrote since the read, at its own sequence:
		// the record read is gone, and what was deleted names nothing a caller removes.
		leader = LeaderEntry{Kind: LeaderServerWritten, Revision: revision}
	}
	return leader, err
}

// DeleteAt deletes key fenced on revision, the revision a read of the key reported, and returns the
// revision the delete landed at. A delete the bucket refuses as a compare-and-swap conflict
// (IsCASConflict: wrong last sequence, 10071, or 10164 from a replicated bucket whose winning write
// is still being replicated) is followed by one read of the key from the stream's
// leader: a failed leader read returns its own error with revision, not the preceding
// compare-and-swap refusal, because the caller cannot judge a conflict it could not read; a record
// the server wrote (ReadFromLeader, LeaderServerWritten), which a direct get reports at another
// stream's sequence however its value reads, is deleted at the sequence it is stored at and that
// sequence returned; any other compare-and-swap refusal is returned as its error with revision, a
// write that landed between the read and the delete being kept. A delete refused for any other
// reason is that error. Each of its deletes, the first and the one after that read, is
// DeleteWithin's fenced form under ctx, DeleteWithin(ctx, key, jetstream.LastRevision(revision)),
// so none of it is sent once ctx is canceled, nor after ctx's deadline while the lag of a
// deadline's timer stays under noStreamMargin (writtenWithin). The fenced delete, and the
// fallback's delete where it makes one, go through kv itself, so a handle counting sends
// (CountingSends) counts each send of them on the handle's own series the moment it goes out,
// each send again of one no stream took and a refused one included, unless the handle refuses the
// key before sending anything: a caller counts with kv.CountingSends(sent).DeleteAt(ctx, key,
// revision). The leader read counts nothing.
func (kv KeyValue) DeleteAt(ctx context.Context, key string, revision uint64) (uint64, error) {
	err := kv.DeleteWithin(ctx, key, jetstream.LastRevision(revision))
	if err == nil || !IsCASConflict(err) {
		return revision, err
	}
	// A record the server wrote, which a direct get reports at another stream's sequence however
	// its value reads (ReadFromLeader, LeaderServerWritten), is deleted at the sequence the leader
	// reports it stored at, fenced there. Any other newest message - a writer's record, a marker, none -
	// leaves the refusal standing for the caller to answer.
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
	if err := kv.check(key, putOverhead(kv.Bucket())); err != nil {
		return err
	}
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	_, err := writtenOn(kv, key, watched(kv, func() (struct{}, error) { return struct{}{}, kv.legacy.Purge(key, opts...) }))
	return kvAnswer(key, err)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	_, err := writtenOn(kv, kv.keySubjects(key), func() (struct{}, error) { return struct{}{}, kv.legacy.Purge(key, opts...) })
	return kvAnswer(key, err)
=======
	_, err := writtenOn(kv, kv.keySubjects(key), func() (struct{}, error) { return struct{}{}, kv.legacy.Purge(key, opts...) })
	return kv.full(kvAnswer(key, err))
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
}

// Status reads the bucket's status through the legacy handle, which waits out that handle's
// JetStream MaxWait: the open-time read of a bucket's TTL and a store's health probe, whose
// openers chose that wait. A read held to RequestTimeout instead is ReadStreamState. A read while
// the bus reconnects fails as ErrReconnecting (watchedOn).
func (kv KeyValue) Status() (nats.KeyValueStatus, error) {
	return refusedOn(kv, []string{jsAPI("STREAM.INFO", "KV_"+kv.Bucket())}, watched(kv, kv.legacy.Status))
}

// Bounded is call, a bucket call on conn that takes no context, as a caller holding ctx waits for
// it: nats.go's KV reads, writes and deletes take none and wait out the JetStream MaxWait (10 s), so
// the wait ends at the earlier of call's answer and ctx's end. conn is the connection the bucket's
// handle is on (KeyValue.Conn), and nil waits for none.
//
// call starts only once conn can take it. While nats.go reconnects conn, which with the reconnect
// buffer off refuses every send at once, call waits for the connection within ctx
// (awaitConnected). A ctx that ends in that wait starts no call: answered is false, and err is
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
// A start's waits on the cluster pass a nil conn (sentAgain, limitedRead): their requests go
// through a JetStream context that names a
// send nats.go refuses while it reconnects (namedRequests), so such a send fails at once as
// ErrReconnecting, and the step ends on that answer as it ends on any answer that is not a silence
// (unanswered). A call that waits for its client's connection itself passes a nil conn too: a send
// window's first pin (window.pinFirst). So does a call that reads its connection's state itself, an
// intake's flush of its hand-backs (delivery's flushHandBacks). A read of roles.Buckets is not a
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
	if ctx.Done() == nil {
		value, err = call()
		return value, true, err
	}
	if err := awaitConnected(ctx, conn); err != nil {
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
		// The first select can choose ctx.Done even when the answer is ready.
		if got, ok := run.ready(); ok {
			got.raise(log)
			return got.value, true, got.err
		}
		return value, false, run.leave(log, ctx.Err())
	}
}

// boundedRun is call running on a goroutine of its own for a wait that can end before call
// answers (Bounded, boundedBeside). A panic there would end the process with no caller able to
// recover it, so the goroutine recovers it and hands it to the wait as call's answer, which the
// wait raises in the caller (boundedAnswer.raise). Once the wait has left without call's answer
// (leave), no caller is left to reach, and the goroutine panics again with what call panicked
// with, as if it had never recovered it.
type boundedRun[T any] struct {
	answers chan boundedAnswer[T]
	// left is set, under mu, once the wait has left without call's answer.
	mu   sync.Mutex
	left bool
}

// boundedAnswer is call's answer: the value and error it returned, or what it panicked with
// (panicked, nil for an answer call returned) and the stack of its goroutine at the panic.
type boundedAnswer[T any] struct {
	value    T
	err      error
	panicked any
	stack    []byte
}

// startBounded starts call on a goroutine of its own.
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

// ready is call's answer when it is already in answers, which a select over ctx's end or a loss
// can choose ahead of it.
func (run *boundedRun[T]) ready() (boundedAnswer[T], bool) {
	select {
	case got := <-run.answers:
		return got, true
	default:
		return boundedAnswer[T]{}, false
	}
}

// leave ends the wait without call's answer and returns err. A panic of call's in the moment
// between the wait's last look for an answer (ready) and leave is in answers already, since left
// was not yet set, and is raised here; a panic after leave is call's goroutine's own.
func (run *boundedRun[T]) leave(log func() *slog.Logger, err error) error {
	run.mu.Lock()
	run.left = true
	run.mu.Unlock()
	if got, ok := run.ready(); ok {
		got.raise(log)
	}
	return err
}

// raise panics again, in the caller, with what call panicked with, once the stack of call's
// goroutine is logged at ERROR to log's logger, since the caller's own trace does not show it.
// An answer call returned raises nothing.
func (got boundedAnswer[T]) raise(log func() *slog.Logger) {
	if got.panicked == nil {
		return
	}
	log().Error("envoy nats a bounded call panicked",
		slog.String("panic", fmt.Sprint(got.panicked)),
		slog.String("stack", string(got.stack)))
	panic(got.panicked)
}

// StreamState is what one STREAM.INFO read says about the stream behind a KV bucket: its name, the
// sequence space it holds, how many messages are in it, when it was created and how long it keeps
// a message (its MaxAge, the bucket's TTL; 0 keeps them for good). A KV revision is a stream
// sequence, so a caller comparing revisions against the bucket's sequence space reads them from
// here. FromLeader says the stream's leader gave the answer (answeredByLeader names the copies that
// answer otherwise); any other copy answers from its own store, whose sequence space can lack a
// write the stream acknowledged.
type StreamState struct {
	Name       string
	FirstSeq   uint64
	LastSeq    uint64
	Msgs       uint64
	Created    time.Time
	MaxAge     time.Duration
	FromLeader bool
}

// ReadStreamState reads the stream behind kv (one STREAM.INFO) through its jetstream context,
// within RequestTimeout (WithBucketReadTimeout's bound where the owning client set one) and ctx,
// fetching the stream afresh so no read shares state with another
// (KeyValue.streams): the read before every watcher a kvwatch.Watcher installs, its stream probe,
// gate, completion check and Check, and each read of the interest marker collector. The legacy
// handle's Status would wait out that handle's JetStream MaxWait, which its opener chose for its
// own reads, however short, so this read bounds itself. It also ends at the loss of kv's
// connection, as every call of the handle does (watched). A stream that is gone is
// nats.ErrStreamNotFound, however the jetstream package names it.
func (kv KeyValue) ReadStreamState(ctx context.Context) (StreamState, error) {
	ctx, cancel := clock.WithShownTimeout(kv.owner.ownClock(), ctx, kv.owner.ownBucketReadTimeout())
	defer cancel()
	stream, err := refusedOn(kv, []string{jsAPI("STREAM.INFO", "KV_"+kv.Bucket())}, watched(kv, func() (jetstream.Stream, error) {
		return kv.streams.Stream(ctx, "KV_"+kv.Bucket())
	}))
	if errors.Is(err, jetstream.ErrStreamNotFound) {
		return StreamState{}, fmt.Errorf("read the stream of KV bucket %s: %w: %w", kv.Bucket(), nats.ErrStreamNotFound, err)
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
		Created:    info.Created,
		MaxAge:     info.Config.MaxAge,
		FromLeader: answeredByLeader(info.Cluster) == nil,
	}, nil
}

// answeredByLeader is nil when the copy of a stream that gave an answer naming cluster - a
// STREAM.INFO, or a page of its subjects - is the stream's leader, and otherwise says why it may
// not be. Which copy answers is nats-server's: the leader, but also a member while the stream has
// no leader, or the preferred member of a stream of one replica scaling up, which answers while
// another server already leads (v2.15.4, jetstream_api.go:2105-2139). Each answer names the server
// its copy holds the stream's leader and every other peer of the stream but the server answering
// (clusterInfo, jetstream_cluster.go:14654-14705), so the answering server is the leader exactly
// when it names a leader and no peer of that name. A copy that names none, a member with no leader,
// which lists itself (:14666-14669), is not the leader. A member that names the real leader among
// its peers is not either: the preferred member of a scale-up, or a member that took the group as
// leaderless (jetstream_api.go:2106), read its state (:2197) and saw a leader elected before it
// read the cluster (:2200). A server that runs no cluster names itself and no peer
// (jetstream_cluster.go:14599-14604).
func answeredByLeader(cluster *jetstream.ClusterInfo) error {
	if cluster == nil || cluster.Leader == "" {
		return errors.New("the copy that answered names no leader of the stream")
	}
	for _, peer := range cluster.Replicas {
		if peer != nil && peer.Name == cluster.Leader {
			return fmt.Errorf("the copy that answered names %s, another peer, the stream's leader", peer.Name)
		}
	}
	return nil
}

// ReadHistory reads every revision of key the bucket holds, oldest first, through a watch of the key
// with its history included (WatchKeys), the watch nats.go's History runs on the legacy watcher
// (KeyValue says why that one never runs), read through firstDelivery. ctx bounds the whole read,
// the watch's create included: nats.go ends the watch's subscription when ctx ends, and the read
// answers ctx's end as it comes, whether or not the watcher's updates ever close (firstDelivery).
// A key with no revision is nats.ErrKeyNotFound, as nats.go's History answers. A watch that ends
// before it has delivered every revision -- ctx ended, or its subscription did -- is an error
// rather than the revisions that arrived, which is what nats.go's History would return: a caller
// that takes the last one for the key's latest would take an older revision for it.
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

// firstDelivery reads the first delivery of one watch of the KV key pattern keys (WatchKeys, with
// opts), handing take each entry it delivers, in order, up to the nil entry nats.go ends that
// delivery with. It is the one read of a watch's first delivery, ReadHistory's and newestWatched's
// for HeldEntries, so the rules such a read keeps hold in one place. The watch runs in a context
// derived from ctx and cancelled as the read returns, since nats.go parks a goroutine on the
// watch's context until it ends (WatchKeys). The nil entry makes the read complete.
// A watcher stop sends a consumer delete under JetStream's own wait, which ctx cannot end.
// Stop therefore runs separately. A completed read waits for it only while ctx remains live,
// then returns its completed result. Its drain reads while Stop runs, joins the stop and
// keeps the bounded tail (drainAfterStop).
//
// nats.go's delivery waits holding the watcher's lock while the 256-entry buffer is full, until
// the watcher is stopped or the watch's context ends (jetstream/kv.go WatchFiltered's send, since
// v1.56.0), and then drops what is left. The drain keeps the tail it reads bounded
// (AbandonedWatcherDrain).
//
// WatchKeys' error is returned unchanged. Before the nil entry, ctx ending or updates closing
// returns complete false with no error. The caller reads its own ctx to distinguish those cases
// and name its error. When ctx ends the read, retirement owns that incomplete watch and does not
// hold the caller (retireRead).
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

// DrainWatcher reads watcher's updates until nats.go closes them, which it does once the
// subscription a stop ended has delivered what it held. Since v1.56.0 a stopped watcher's delivery
// gives up on a full 256-entry buffer instead of parking its subscription's goroutine
// (jetstream/kv.go WatchFiltered's send), so the read ends soon after the stop.
func DrainWatcher(watcher jetstream.KeyWatcher) {
	for range watcher.Updates() {
	}
}

// AbandonedWatcherDrain bounds how long the retirement of a watcher no caller keeps goes on reading
// its entries after its stop returns: the bus's (drainAfterStop, for retireWatcher and
// firstDelivery) and kvwatch's (retireWithin and scanFirstDelivery). nats.go closes a watcher's
// updates once its subscription has delivered what it holds, which a stopped subscription does
// well inside this.
// nats.go v1.55.0 also left a watcher whose updates nothing closed: a watch whose context ended
// after the server answered its consumer's create and before WatchFiltered set the handler that
// closes the updates. Since v1.56.0 SetClosedHandler runs a handler set after its subscription
// closed (nats-io/nats.go b1914724), so nats.go no longer leaves that window. The bound still ends
// a read of a watcher whose updates nothing closes; no caller keeps such a watcher, so what it
// delivers is dropped either way (kvwatch's TestAnAbandonedWatchersDiscardEnds).
const AbandonedWatcherDrain = time.Second

// retireWatcher retires watcher, which no caller holds: a watch a refusal answered first
// (watchRefused) or whose request wait passed first (watchWithin). It is retireRead of the
// watcher's updates, taken on the retirement's own goroutine.
func (kv KeyValue) retireWatcher(watcher jetstream.KeyWatcher) {
	kv.retireRead(watcher, watcher.Updates())
}

// retireRead retires watcher, whose updates its caller has already taken from it (updates), so
// no retirement takes them a second time: it stops the watcher on a goroutine of its own and reads
// and drops updates while the stop runs and after it (drainAfterStop).
func (kv KeyValue) retireRead(watcher jetstream.KeyWatcher, updates <-chan jetstream.KeyValueEntry) {
	kv.drainAfterStop(updates, stopAside(watcher))
}

// A watcher stop sends its consumer delete under JetStream's own wait, not the read's context.
// Running it separately lets the read honor cancellation while retirement still joins the stop.
func stopAside(watcher jetstream.KeyWatcher) <-chan struct{} {
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		_ = watcher.Stop()
	}()
	return stopped
}

// drainAfterStop drops updates while the stop runs, then drains the stopped watcher within its
// bound. An updates channel that closes first still leaves this goroutine joining the stop.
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

// drainStopped drops the remaining updates after Stop returned. The existing abandoned-watcher
// bound runs on the owning client's clock and also ends a channel that nats.go never closes.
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
