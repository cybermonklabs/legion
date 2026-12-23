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

func refusedOn[T any](kv KeyValue, subjects []string, call func() (T, error)) (T, error) {
	return refusedBy(kv.owner, subjects, call)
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
	denied := func(sentAt time.Time) error { return kv.owner.deniedPublishMatching(create.matches, sentAt) }
	held := func() (*KeyWatcher, error) { return keyWatcher(kv.watchWithin(ctx, watch)) }
	watcher, err := refusedByRecord(kv.owner, denied, held, func(watcher *KeyWatcher) { kv.retireWatcher(watcher) })
	if err == nil && kv.owner.hasBucketRefusalLog.Load() {
		kv.owner.clearBucketRefusals([]string{create.prefix})
	}
	return watcher, err
}

func refusedAfterOn[T any](kv KeyValue, subjects func() []string, call func() (T, error)) (T, error) {
	return refusedAfter(kv.owner, subjects, call)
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
