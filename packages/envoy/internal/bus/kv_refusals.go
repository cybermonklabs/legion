// The reading of the server's refusals for the calls a KeyValue makes: the record of the client
// that owns the handle's connection, read for a call as it arrives or once the call is left
// unanswered, the subjects each call lists, and the shape of the create a watch sends.

package bus

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// refusedOn is call, a request kv makes once in a while of its bucket's stream (a read of the
// stream), read for the server's refusal of subjects as it arrives (refusedBy), in the record of
// the client that owns kv's connection, found when kv was built. A handle on a connection no
// client owns sends as call does.
func refusedOn[T any](kv KeyValue, subjects []string, call func() (T, error)) (T, error) {
	return refusedBy(kv.owner, subjects, call)
}

// watchRefused is watch, the construction of a watcher whose consumer create has the shape create
// describes, made under ctx and held to the request wait of the client that owns kv's connection
// or else to the handle's default wait (watchWithin), read for the server's refusal of a create of
// that shape as it arrives (refusedByRecord), in that client's record: a watch the grant refuses
// ends at once naming its refusal, and one the grant allows returns its own watcher whatever other
// request on the connection the server refuses meanwhile. A refusal that answers the watch before
// its construction returns leaves that construction running to its own end, which the wait bounds
// too, and a watcher it then builds is retired, since no caller holds it (retireWatcher; a grant
// that refuses a consumer by name is the one way to get there: watchCreate.matches). A handle on a
// connection no client owns watches as watch does, under ctx, held only to the handle's default
// wait (watchWithin), with no record to read. The watcher is the bus's own (KeyWatcher), on kv's
// connection, so its stop, a retirement's among them, ends at that connection's loss.
func (kv KeyValue) watchRefused(ctx context.Context, create watchCreate, watch func(context.Context) (jetstream.KeyWatcher, error)) (*KeyWatcher, error) {
	keyWatcher := func(watcher jetstream.KeyWatcher, err error) (*KeyWatcher, error) {
		if err != nil {
			return nil, err
		}
		return &KeyWatcher{KeyWatcher: watcher, owner: kv.owner, conn: kv.Conn()}, nil
	}
	if kv.owner == nil {
		return keyWatcher(kv.watchWithin(ctx, watch))
	}
	denied := func(sentAt time.Time) error { return kv.owner.deniedPublishMatching(create.matches, sentAt) }
	held := func() (*KeyWatcher, error) { return keyWatcher(kv.watchWithin(ctx, watch)) }
	watcher, err := refusedByRecord(kv.owner, denied, held, func(watcher *KeyWatcher) { kv.retireWatcher(watcher) })
	if err == nil && kv.owner.hasBucketRefusalLog.Load() {
		kv.owner.clearBucketRefusals([]string{create.prefix})
	}
	return watcher, err
}

// refusedAfterOn is call, a read or a write of one key, which the bus makes on every request it
// serves, made on the caller's goroutine (refusedAfter). A refusal names the request after its
// own wait, but a read from the stream's leader ends as its refusal arrives (leaderGet); an answer
// clears any logged refusal for that bucket and request kind. A call the loss of its connection cut
// off is unanswered too (watched, which every KeyValue call hands its call through), so it names a
// refusal the record holds as well. Only the subjects the call sends are listed, so a refusal of
// another kind is another call's to clear.
func refusedAfterOn[T any](kv KeyValue, subjects func() []string, call func() (T, error)) (T, error) {
	return refusedAfter(kv.owner, subjects, call)
}

// writtenOn is refusedAfterOn for send, a write of key through the legacy handle (Put,
// PutString, Create, Update, Delete, Purge), sent again while the server answers that no stream
// took it (sentAgainWhileNoStream): for up to kv's noStreamLimit from the first send
// (RequestTimeout by default), no send again starting within noStreamMargin of that span's end.
// After a no-stream answer, kv's bucket stream is read and, on a stream-not-found answer,
// checked against the meta leader's STREAM.NAMES so a
// lagging assigned member does not stop the write while a deletion or a refused or unanswered
// names read falls back to stop (sentAgainOn, streamGone). The span is armed only once the first
// send draws that answer, so a write the stream takes arms none. The legacy handle's calls take no
// context, so the send in flight when the span ends runs out the legacy handle's configured
// MaxWait, nats.go's own sends again included; that wait can differ from RequestTimeout. The
// refusal of the key's subject (keySubjects) is read around the whole of it: a write whose last
// send the server left unanswered names the refusal after that send's own wait (refusedAfterOn).
// Each call of send, the first and each send again, is counted on kv's series immediately before
// it (countSend, CountingSends); sentAgainOn hands the first send's answer back without sending it
// again, so that send counts once.
func writtenOn[T any](kv KeyValue, key string, send func() (T, error)) (T, error) {
	return refusedAfterOn(kv, kv.keySubjects(key), func() (T, error) {
		started := time.Now()
		kv.countSend(key)
		value, err := send()
		if !isNoStreamResponse(err) {
			return value, err
		}
		span, cancel := context.WithDeadline(context.Background(), started.Add(kv.noStreamLimit()))
		defer cancel()
		return sentAgainOn(kv, span, value, err, func() (T, error) {
			kv.countSend(key)
			return send()
		})
	})
}

type kvWriteCheckKey struct{}

type kvWriteCheck struct {
	bucket string
	key    string
	check  func(context.Context) error
}

// WithKVWriteCheck checks an update or delete of one key in one bucket immediately
// before each send attempt. Reads and operations on other keys do not run the check.
func WithKVWriteCheck(ctx context.Context, bucket, key string, check func(context.Context) error) context.Context {
	if check == nil {
		return ctx
	}
	return context.WithValue(ctx, kvWriteCheckKey{}, kvWriteCheck{bucket: bucket, key: key, check: check})
}

// A check's read can fail with a bus error, but that does not make the write a
// failed send eligible for the bus's resend or permission handling.
var errKVWriteCheck = errors.New("key-value write check refused")

// writtenWithin is writtenOn for a write of key through the jetstream handle under its caller's
// context (CreateWithin, UpdateWithin, PutWithin, DeleteWithin). The first send keeps caller's wait,
// ending noStreamMargin before caller's deadline when it has one, and at once when caller is
// canceled. Only a first answer of "no response from stream" arms a retry span: kv's noStreamLimit
// from the first send's start, or caller's deadline when sooner (noStreamDeadlineFrom). Retry
// sends end noStreamMargin before that span. nats.go sends no request once its context has ended,
// its own sends again included (nats.go v1.55.0 jetstream/publish.go:281-287). So while the lag of
// a deadline's timer stays under noStreamMargin, no part of a write its caller has given up on is
// sent after caller's deadline, and none after caller canceled; a request already on the wire
// still reaches the server. Each method reads the answer returned as the answer of one send
// (tooLarge, kvAnswer, legacyAnswer), a send whose context ended answering that end. Each call of
// send, the first and each send again, is counted on kv's series immediately before it
// (countSend), as writtenOn counts its own, but only while the context that send is made under has
// not ended: nats.go returns a context's end before it publishes anything (nats.go v1.55.0
// context.go:47-51), so a send whose context has already ended - a caller with less than
// noStreamMargin left, or one canceled after BoundedOn's check - sends nothing and counts nothing.
// A context that ends between that check and nats.go's own is the one send of an ended context
// that is counted and does not go out.
func writtenWithin[T any](kv KeyValue, caller context.Context, key string, send func(context.Context) (T, error)) (T, error) {
	started := time.Now()
	firstCtx := caller
	if callerDeadline, ok := caller.Deadline(); ok {
		var cancelFirst context.CancelFunc
		firstCtx, cancelFirst = context.WithDeadline(caller, callerDeadline.Add(-noStreamMargin))
		defer cancelFirst()
	}
	guard, _ := caller.Value(kvWriteCheckKey{}).(kvWriteCheck)
	var checkErr error
	sendOnce := func(ctx context.Context) (T, error) {
		if ctx.Err() == nil {
			if guard.check != nil && guard.key == key && guard.bucket == kv.Bucket() {
				if checkErr = guard.check(ctx); checkErr != nil {
					var zero T
					return zero, errKVWriteCheck
				}
				if err := ctx.Err(); err != nil {
					var zero T
					return zero, err
				}
			}
			kv.countSend(key)
		}
		return send(ctx)
	}
	value, err := refusedAfterOn(kv, kv.keySubjects(key), func() (T, error) {
		value, err := sendOnce(firstCtx)
		if !isNoStreamResponse(err) {
			return value, err
		}
		deadline := kv.noStreamDeadlineFrom(caller, started)
		span, cancelSpan := context.WithDeadline(caller, deadline)
		defer cancelSpan()
		retrySends, cancelRetries := context.WithDeadline(caller, deadline.Add(-noStreamMargin))
		defer cancelRetries()
		return sentAgainOn(kv, span, value, err, func() (T, error) {
			return sendOnce(retrySends)
		})
	})
	if checkErr != nil {
		return value, checkErr
	}
	return value, err
}

// countSend counts one send of a write or delete of key on kv's series (CountingSends), nil for
// none, immediately before it is made: each send writtenOn or writtenWithin makes, and the write
// over a delete or purge marker that a counting handle's create sends after the stream refused its
// create (legacyCreateOverMarker, createOverMarker). nats.go refuses a key outside its alphabet
// before sending anything, so such a key counts nothing (natsKeyValid); the handle's own check
// refuses every other key it will not send before writtenOn or writtenWithin is reached.
// writtenWithin and createOverMarker call it only for a send whose context has not ended: nats.go
// returns that end before it publishes (nats.go v1.55.0 context.go:47-51), so a send whose
// context has already ended counts nothing, and a context that ends between that check and
// nats.go's own is the one send of an ended context that is counted and does not go out.
// writtenOn's sends, and legacyCreateOverMarker's, take no context.
func (kv KeyValue) countSend(key string) {
	if kv.sends != nil && natsKeyValid(key) {
		kv.sends.Inc()
	}
}

// noStreamLimit is how long a write of kv's that no stream took is sent again for (writtenOn,
// writtenWithin): kv's noStreamWait, RequestTimeout when zero. It runs on the wall clock,
// independently of the legacy handle's configured MaxWait.
func (kv KeyValue) noStreamLimit() time.Duration {
	if kv.noStreamWait > 0 {
		return kv.noStreamWait
	}
	return RequestTimeout
}

// noStreamDeadlineFrom is the end of the retry span for a write of kv's under caller:
// kv's noStreamLimit from started, or caller's deadline when that comes first.
func (kv KeyValue) noStreamDeadlineFrom(caller context.Context, started time.Time) time.Time {
	deadline := started.Add(kv.noStreamLimit())
	if callerDeadline, ok := caller.Deadline(); ok && callerDeadline.Before(deadline) {
		return callerDeadline
	}
	return deadline
}

// sentAgainOn is sentAgainWhileNoStream within span for a write whose first send answered value
// and err, "no response from stream": that answer is the loop's first, each later one is send's,
// and kv's bucket stream is read after each such answer (streamGone). On a stream-not-found
// answer, which a lagging member holding the assignment can also give before building its local
// copy, it reads $JS.API.STREAM.NAMES filtered by $KV.<bucket>.> from the meta leader within the
// same run's read limit, reading the server's refusal as it arrives (refusedOn): listed keeps
// sending again, and absent, refused, unanswered or any error falls back to stop.
func sentAgainOn[T any](kv KeyValue, span context.Context, value T, err error, send func() (T, error)) (T, error) {
	first := true
	replay := func() (T, error) {
		if first {
			first = false
			return value, err
		}
		return send()
	}
	gone := func(ctx context.Context) bool {
		if kv.streams == nil {
			return false
		}
		stream := "KV_" + kv.Bucket()
		subject := "$KV." + kv.Bucket() + ".>"
		return streamGone(ctx, kv.owner,
			func() error {
				_, err := kv.streams.Stream(ctx, stream)
				return err
			},
			func(readCtx context.Context) (bool, error) {
				return refusedOn(kv, []string{jsAPI("STREAM.NAMES")}, func() (bool, error) {
					lister := kv.streams.StreamNames(readCtx, jetstream.WithStreamListSubject(subject))
					found := false
					for name := range lister.Name() {
						if name == stream {
							found = true
						}
					}
					if err := lister.Err(); err != nil {
						return false, err
					}
					return found, nil
				})
			},
		)
	}
	return sentAgainWhileNoStream(span, replay, gone)
}

// keySubjects is the subject a write of key publishes to: "$KV.<bucket>.<key>" (nats.go@v1.55.0
// kv.go:383-385, the default KV prefix).
func (kv KeyValue) keySubjects(key string) func() []string {
	return func() []string { return []string{"$KV." + kv.Bucket() + "." + key} }
}

// getSubjects is the one request a read of key's last value sends: a direct get of the key's last
// message through a handle that reads directly, and a get from the stream's leader through one
// that does not (readsDirect; nats.go@v1.55.0 kv.go:642-686, js.go:210-217, jsm.go:1304-1332).
// The other is not listed: a read takes the refusal of any subject it lists, and a refusal of a
// request it never sends is another read's to answer.
func (kv KeyValue) getSubjects(key string) func() []string {
	return func() []string {
		stream := "KV_" + kv.Bucket()
		if readsDirect(kv.legacy) {
			return []string{jsAPI("DIRECT.GET", stream, "$KV."+kv.Bucket()+"."+key)}
		}
		return []string{jsAPI("STREAM.MSG.GET", stream)}
	}
}

// revisionSubjects is the one request a read of one revision sends: a direct get by sequence
// through a handle that reads directly, and a get from the stream's leader through one that does
// not (readsDirect; nats.go@v1.55.0 kv.go:642-668, js.go:210-214, jsm.go:1304-1332).
func (kv KeyValue) revisionSubjects() []string {
	stream := "KV_" + kv.Bucket()
	if readsDirect(kv.legacy) {
		return []string{jsAPI("DIRECT.GET", stream)}
	}
	return []string{jsAPI("STREAM.MSG.GET", stream)}
}

// natsPackage is the import path of nats.go, whose legacy KV handle readsDirect reads.
var natsPackage = reflect.TypeFor[nats.Conn]().PkgPath()

// readsDirect reports whether legacy, a legacy KV handle, sends its reads of a key and of a
// revision as direct gets, which any copy of the bucket answers, rather than as gets from the
// stream's leader. A handle this package wraps around nats.go's states it (statedReads), and is
// asked first: an edge listener's (streamMessageReads, WithStreamMessageReads) sends every read
// as a get from the stream's leader whatever its stream allows, so the nats.go handle inside it,
// built for a stream that allows direct gets, would answer for a request it never sends. nats.go
// decides that for its own handle once, as it builds the handle, from its stream's
// AllowDirect, keeps it in the handle's unexported useDirect, and reports it through no method
// (nats.go@v1.55.0 kv.go:562-574, 642-668, 1353-1364), so it is read off the handle: a read of the
// stream now would cost a request, and could answer otherwise than the read the handle was built
// from. A read asks this only if unanswered or if a bucket refusal has been logged (refusedAfter).
//
// Any other handle nats.go did not build, a test's double (NewKeyValue), states nothing and is
// taken to read directly, whatever handle it wraps, as nats.go's handle on every bucket this build
// creates does (Get). So is a nats.go handle that holds no such field:
// TestAReadTakesOnlyTheRefusalOfTheRequestItsHandleSends fails on it, since its handle on a stream
// without AllowDirect would then be read as a direct one.
func readsDirect(legacy nats.KeyValue) bool {
	if stated, ok := legacy.(statedReads); ok {
		return stated.readsDirectly()
	}
	handle := reflect.ValueOf(legacy)
	if handle.Kind() != reflect.Pointer || handle.IsNil() {
		return true
	}
	kvs := handle.Elem()
	if kvs.Kind() != reflect.Struct || kvs.Type().PkgPath() != natsPackage {
		return true
	}
	useDirect := kvs.FieldByName("useDirect")
	if useDirect.Kind() != reflect.Bool {
		return true
	}
	return useDirect.Bool()
}

// statedReads is a legacy KV handle that states how it sends its reads of a key and of a revision,
// which readsDirect asks before it reads nats.go's handle: one this package wraps around nats.go's
// whose reads are not the requests nats.go's handle would send (streamMessageReads).
type statedReads interface {
	// readsDirectly reports whether the handle sends its reads as direct gets.
	readsDirectly() bool
}

// watchCreate is the shape of the request a watch sends to create its consumer, as nats.go builds
// it (nats.go@v1.55.0 jetstream/kv.go:1356-1361, js.go:1877 and 1963-1969, jsm.go:505-525):
// prefix, `$JS.API.CONSUMER.CREATE.KV_<bucket>.`, then the consumer's name, then, for a watch of
// one key, a dot and filter, `$KV.<bucket>.<key>` (every key, `$KV.<bucket>.>`, for a watch given
// none, jetstream/kv.go:1268-1274). A watch of several keys sends their filters in the request's
// body and none in its subject, so its filter is empty.
type watchCreate struct {
	prefix, filter string
}

// watchCreate is the shape of the create a watch of keys through kv sends.
func (kv KeyValue) watchCreate(keys []string) watchCreate {
	create := watchCreate{prefix: jsAPI("CONSUMER.CREATE", "KV_"+kv.Bucket()) + "."}
	switch len(keys) {
	case 0:
		create.filter = "$KV." + kv.Bucket() + "." + jetstream.AllKeys
	case 1:
		create.filter = "$KV." + kv.Bucket() + "." + keys[0]
	}
	return create
}

// matches reports whether subject is a create of this shape: prefix, one token for the name, and
// then a dot and the filter, or nothing after the name when there is no filter. nats.go picks the
// name at random as it sends the create (getHash(nuid.Next()), js.go:1968), so a grant cannot
// tell two creates of one shape apart by it: the refusal of a create of this shape is the refusal
// this watch's own create meets. A create of the bucket's stream of another shape -- a watch of
// another key, or a watch of one key beside one of several -- is another request, which a grant can
// refuse while it allows this watch's, so it never answers this watch. The one exception is a grant
// that refuses one consumer by name, as it can a durable's: the refusal of that consumer's create
// answers a watch of the same shape too, before the watch's own create, which the grant allows, has
// built its watcher, and watchRefused stops that watcher.
func (create watchCreate) matches(subject string) bool {
	rest, ok := strings.CutPrefix(subject, create.prefix)
	if !ok {
		return false
	}
	name, filter, filtered := strings.Cut(rest, ".")
	if name == "" {
		return false
	}
	if create.filter == "" {
		return !filtered
	}
	return filtered && filter == create.filter
}
