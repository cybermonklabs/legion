package bus

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/eventline"
)

func refusedOn[T any](kv KeyValue, subjects []string, call func() (T, error)) (T, error) {
	return refusedByMatch(kv.owner, kv.Conn(), subjectIn(subjects), call, nil, subjects...)
}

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
	held := func() (*KeyWatcher, error) { return keyWatcher(kv.watchWithin(ctx, watch)) }
	watcher, err := refusedByMatch(kv.owner, kv.Conn(), create.matches, held, func(watcher *KeyWatcher) { kv.retireWatcher(watcher) })
	if err == nil && kv.owner.hasBucketRefusalLog.Load() {
		kv.owner.clearBucketRefusals([]string{create.prefix})
	}
	return watcher, err
}

func refusedAfterOn[T any](kv KeyValue, subjects func() []string, call func() (T, error)) (T, error) {
	return refusedAfter(kv.owner, kv.Conn(), subjects, call)
}

// readDefinitely gives a read of kv that a refusal left uncertain its definite answer: read runs again
// on a connection of its own, against a handle of kv's bucket that it opens there as the bus opens its
// handles (legacyOn, watchOn), so each publish on that connection is the read's (answeredDefinitely).
// A handle with no client keeps the uncertain outcome.
func readDefinitely[T any](ctx context.Context, kv KeyValue, value T, err error, read func(ctx context.Context, nc *nats.Conn) (T, error)) (T, error) {
	return answeredDefinitely(ctx, kv.owner, value, err, read)
}

// legacyOn opens kv's bucket on nc as a nats.go legacy handle, reading its messages as kv's handle
// reads them (newStreamMessageReads).
func (kv KeyValue) legacyOn(nc *nats.Conn) (nats.KeyValue, error) {
	js, err := JetStreamOn(nc)
	if err != nil {
		return nil, err
	}
	legacy, err := js.KeyValue(kv.Bucket())
	if err != nil {
		return nil, err
	}
	if _, reads := kv.legacy.(streamMessageReads); reads || kv.owner != nil && kv.owner.streamMessageReads {
		return newStreamMessageReads(kv.owner, nc, legacy)
	}
	return legacy, nil
}

// watchOn opens kv's bucket on nc as a jetstream handle with kv's client's options.
func (kv KeyValue) watchOn(ctx context.Context, nc *nats.Conn) (jetstream.KeyValue, error) {
	opts := kv.owner.jetStreamOptions()
	if kv.defaultWait > 0 {
		opts = append(opts, jetstream.WithDefaultTimeout(kv.defaultWait))
	}
	js, err := jetstream.New(nc, opts...)
	if err != nil {
		return nil, err
	}
	return js.KeyValue(ctx, kv.Bucket())
}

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

func writtenWithin[T any](kv KeyValue, caller context.Context, key string, send func(context.Context) (T, error)) (T, error) {
	started := time.Now()
	firstCtx := caller
	if callerDeadline, ok := caller.Deadline(); ok {
		var cancelFirst context.CancelFunc
		firstCtx, cancelFirst = context.WithDeadline(caller, callerDeadline.Add(-NoStreamMargin))
		defer cancelFirst()
	}
	return refusedAfterOn(kv, kv.keySubjects(key), func() (T, error) {
		if firstCtx.Err() == nil {
			kv.countSend(key)
		}
		value, err := send(firstCtx)
		if !isNoStreamResponse(err) {
			return value, err
		}
		deadline := kv.noStreamDeadlineFrom(caller, started)
		span, cancelSpan := context.WithDeadline(caller, deadline)
		defer cancelSpan()
		retrySends, cancelRetries := context.WithDeadline(caller, deadline.Add(-NoStreamMargin))
		defer cancelRetries()
		return sentAgainOn(kv, span, value, err, func() (T, error) {
			if retrySends.Err() == nil {
				kv.countSend(key)
			}
			return send(retrySends)
		})
	})
}

func (kv KeyValue) countSend(key string) {
	if kv.sends != nil && natsKeyValid(key) {
		kv.sends.Inc()
	}
}

func (kv KeyValue) noStreamLimit() time.Duration {
	if kv.noStreamWait > 0 {
		return kv.noStreamWait
	}
	return RequestTimeout
}

func (kv KeyValue) noStreamDeadlineFrom(caller context.Context, started time.Time) time.Time {
	deadline := started.Add(kv.noStreamLimit())
	if callerDeadline, ok := caller.Deadline(); ok && callerDeadline.Before(deadline) {
		return callerDeadline
	}
	return deadline
}

func sentAgainOn[T any](kv KeyValue, span context.Context, value T, err error, send func() (T, error)) (T, error) {
	first := true
	replay := func() (T, error) {
		if first {
			first = false
			return value, err
		}
		return send()
	}
	return sentAgainWhileNoStream(span, replay, kv.StreamGone)
}

// StreamGone reports whether kv's bucket stream is gone, read within ctx (streamGone): its info
// read is answered "stream not found", which a lagging member holding the assignment can also give
// before building its local copy, so it then reads $JS.API.STREAM.NAMES filtered by $KV.<bucket>.>
// from the meta leader within the same run's read limit, reading the server's refusal as it arrives
// (refusedOn): listed is a stream that stands, and absent, refused, unanswered or any error is
// gone. An info read that finds the stream, or draws no answer, or fails otherwise - a stream that
// is electing a leader, or a connection that is closed - is not gone, and neither is anything a
// handle with no jetstream context reads. A bucket write that no stream took reads it before it is
// sent again (sentAgainOn), and cmd/listener's lease before it opens its bucket again on a read
// answered no responders (lease.reopenBucket).
func (kv KeyValue) StreamGone(ctx context.Context) bool {
	if kv.streams == nil {
		return false
	}
	stream := "KV_" + kv.Bucket()
	subject := "$KV." + kv.Bucket() + ".>"
	return streamGone(ctx, kv.owner,
		func() error {
			_, err := kv.streams.Stream(ctx, stream)
			eventline.APIError("KeyValue.StreamGone", "STREAM.INFO", err)
			return err
		},
		func(readCtx context.Context) (bool, error) {
			listed := func(ctx context.Context, streams jetstream.JetStream) (bool, error) {
				lister := streams.StreamNames(ctx, jetstream.WithStreamListSubject(subject))
				found := false
				for name := range lister.Name() {
					if name == stream {
						found = true
					}
				}
				if err := lister.Err(); err != nil {
					eventline.APIError("KeyValue.StreamGone", "STREAM.NAMES", err)
					return false, err
				}
				return found, nil
			}
			found, err := refusedOn(kv, []string{jsAPI("STREAM.NAMES")}, func() (bool, error) { return listed(readCtx, kv.streams) })
			return readDefinitely(readCtx, kv, found, err, func(ctx context.Context, nc *nats.Conn) (bool, error) {
				streams, err := jetstream.New(nc, kv.owner.jetStreamOptions()...)
				if err != nil {
					return false, fmt.Errorf("%w: %w", errNoDefiniteAnswer, err)
				}
				return listed(ctx, streams)
			})
		},
	)
}

func (kv KeyValue) keySubjects(key string) func() []string {
	return func() []string { return []string{"$KV." + kv.Bucket() + "." + key} }
}

func (kv KeyValue) getSubjects(key string) func() []string {
	return func() []string {
		stream := "KV_" + kv.Bucket()
		if readsDirect(kv.legacy) {
			return []string{jsAPI("DIRECT.GET", stream, "$KV."+kv.Bucket()+"."+key)}
		}
		return []string{jsAPI("STREAM.MSG.GET", stream)}
	}
}

func (kv KeyValue) revisionSubjects() []string {
	stream := "KV_" + kv.Bucket()
	if readsDirect(kv.legacy) {
		return []string{jsAPI("DIRECT.GET", stream)}
	}
	return []string{jsAPI("STREAM.MSG.GET", stream)}
}

var natsPackage = reflect.TypeFor[nats.Conn]().PkgPath()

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

type statedReads interface {
	readsDirectly() bool
}

type watchCreate struct {
	prefix, filter string
}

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
