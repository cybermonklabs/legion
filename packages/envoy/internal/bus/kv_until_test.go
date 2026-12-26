package bus

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnOwnerlessSecondaryBucketLookupKeepsItsLegacyWallEnd(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		const bucket = "absolute_secondary"
		wire := newUntilWire(t)
		conn := wire.Connect(t)
		raw, err := JetStreamUntil(testwait.Context(t), conn, testnats.GiveUpDeadline(t))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := raw.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage}); err != nil {
			t.Fatal(err)
		}
		end := time.Now().Add(500 * time.Millisecond)
		js, err := JetStreamUntil(testwait.Context(t), conn, clock.DeadlineAt(end, true), nats.MaxWait(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		held := wire.Hold(openSubject(bucket))
		held.skip = 1
		var completed time.Time
		opened := runCall(func() (KeyValue, error) {
			kv, err := OpenKeyValue(context.Background(), conn, js, bucket)
			completed = time.Now()
			return kv, err
		})
		testwait.Receive(t, "the secondary modern lookup's real reply after the legacy lookup answered", held.Withheld())
		testwait.Receive(t, "the secondary modern lookup to end at the retained wall deadline", opened.done)
		if !errors.Is(opened.err, context.DeadlineExceeded) || !completed.Equal(end) {
			t.Fatalf("the secondary lookup answered %v at %s, want deadline at %s", opened.err, completed, end)
		}
		if sent := wire.Sent(openSubject(bucket)); sent < 2 {
			t.Fatalf("bucket lookup sent %d requests, want the answered legacy and withheld modern lookups", sent)
		}
	})
}

func TestAnOwnerlessLegacyKVRoundTripKeepsItsConstructorLifetime(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		const bucket = "absolute_kv_lifetime"
		wire := newUntilWire(t)
		conn := wire.Connect(t)
		raw, err := JetStreamUntil(testwait.Context(t), conn, testnats.GiveUpDeadline(t))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := raw.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage}); err != nil {
			t.Fatal(err)
		}
		end := time.Now().Add(time.Second)
		js, err := JetStreamUntil(testwait.Context(t), conn, clock.DeadlineAt(end, true), nats.MaxWait(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		setup, cancelSetup := context.WithCancel(testwait.Context(t))
		kv, err := OpenKeyValue(setup, conn, readsRefusals(conn, requestsUnder(setup, js)), bucket)
		cancelSetup()
		if err != nil {
			t.Fatal(err)
		}
		kv = NewKeyValue(kv.Legacy(), kv.WatchHandle(), kv.Streams())
		if _, err := kv.Legacy().Put("key", []byte("retained")); err != nil {
			t.Fatalf("the setup's cancellation ended the retained handle: %v", err)
		}
		held := wire.Hold(jsAPI("DIRECT.GET", "KV_"+bucket))
		var completed time.Time
		read := runCall(func() (nats.KeyValueEntry, error) {
			entry, err := kv.Legacy().Get("key")
			completed = time.Now()
			return entry, err
		})
		testwait.Receive(t, "the retained legacy KV get's answer to be withheld", held.Withheld())
		testwait.Receive(t, "the retained get to end at its original wall deadline", read.done)
		if !errors.Is(read.err, context.DeadlineExceeded) || !completed.Equal(end) {
			t.Fatalf("the retained get answered %v at %s, want deadline at %s", read.err, completed, end)
		}
	})
}

func openUntilWatchBucket(t testing.TB, conn *nats.Conn, bucket string, life context.Context, end clock.Deadline, opts ...jetstream.JetStreamOpt) KeyValue {
	t.Helper()
	raw, err := JetStreamUntil(testwait.Context(t), conn, testnats.GiveUpDeadline(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	js, err := JetStreamUntil(life, conn, end)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := js.KeyValue(bucket)
	if err != nil {
		t.Fatal(err)
	}
	streams, err := jetstream.New(conn, opts...)
	if err != nil {
		t.Fatal(err)
	}
	setup, cancelSetup := clock.WithShownDeadline(testwait.Context(t))
	defer cancelSetup()
	watch, err := streams.KeyValue(setup, bucket)
	if err != nil {
		t.Fatal(err)
	}
	return NewKeyValue(legacy, watch, streams)
}

func TestAModernKVWatcherSurvivesSetupEndAndFollowsBothLifetimes(t *testing.T) {
	t.Parallel()
	for _, cancelConstructor := range []bool{false, true} {
		name := "watch context"
		if cancelConstructor {
			name = "constructor context"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testwait.Bubble(t, func(t testing.TB) {
				const bucket = "until_watch_life"
				wire := newUntilWire(t)
				conn := wire.Connect(t)
				constructor, cancelConstructorLife := context.WithCancel(testwait.Context(t))
				defer cancelConstructorLife()
				watching, cancelWatching := context.WithCancel(testwait.Context(t))
				defer cancelWatching()
				end := time.Now().Add(time.Second)
				kv := openUntilWatchBucket(t, conn, bucket, constructor, clock.DeadlineAt(end, true))
				watcher, err := kv.WatchKeys(watching, "key")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = watcher.Stop() })
				if initial := testwait.Receive(t, "the empty watch's initial delivery marker", watcher.Updates()); initial != nil {
					t.Fatalf("initial delivery = %v, want the empty marker", initial)
				}
				if !time.Now().Before(end) {
					t.Fatal("the successful watcher and initial marker did not precede the retained wall setup end")
				}
				passed, cancelPassed := context.WithDeadline(testwait.Context(t), end)
				defer cancelPassed()
				testwait.Receive(t, "the retained wall setup end after successful watch creation", passed.Done())
				raw, err := JetStreamUntil(testwait.Context(t), wire.Connect(t), testnats.GiveUpDeadline(t))
				if err != nil {
					t.Fatal(err)
				}
				native, err := raw.KeyValue(bucket)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := native.Put("key", []byte("after setup end")); err != nil {
					t.Fatal(err)
				}
				entry := testwait.Receive(t, "a native KV update after the temporary wall setup end", watcher.Updates())
				if entry == nil || string(entry.Value()) != "after setup end" {
					t.Fatalf("the successful watcher lost its lifetime after setup: %v", entry)
				}
				deleted := jsAPI("CONSUMER.DELETE", "KV_"+bucket)
				if cancelConstructor {
					cancelConstructorLife()
				} else {
					cancelWatching()
				}
				wire.AwaitReply(t, deleted+".")
				drained := runCall(func() (struct{}, error) { DrainWatcher(watcher); return struct{}{}, nil })
				testwait.Receive(t, "the canceled watch's updates channel to close", drained.done)
			})
		})
	}
}

func TestAModernKVWatchDisposesSetupThatCompletesAfterItsWallEnd(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		const bucket = "until_watch_late"
		create := jsAPI("CONSUMER.CREATE", "KV_"+bucket) + "."
		wire := newUntilWire(t)
		conn := wire.Connect(t)
		replied, released := make(chan struct{}), make(chan struct{})
		release := sync.OnceFunc(func() { close(released) })
		t.Cleanup(release)
		var once sync.Once
		end := time.Now().Add(time.Second)
		kv := openUntilWatchBucket(t, conn, bucket, testwait.Context(t), clock.DeadlineAt(end, true), jetstream.WithClientTrace(&jetstream.ClientTrace{
			ResponseReceived: func(subject string, _ []byte, _ nats.Header) {
				if strings.HasPrefix(subject, create) {
					once.Do(func() { close(replied); <-released })
				}
			},
		}))
		var completed time.Time
		setup := runCall(func() (*KeyWatcher, error) {
			watcher, err := kv.WatchKeys(context.Background(), "key")
			completed = time.Now()
			return watcher, err
		})
		testwait.Receive(t, "the real create reply to be received before the native resource returns", replied)
		testwait.Receive(t, "the modern watch setup to return at its retained wall end", setup.done)
		if setup.value != nil || !errors.Is(setup.err, context.DeadlineExceeded) || !completed.Equal(end) {
			t.Fatalf("abandoned watch setup = (%v, %v) at %s, want nil and deadline at %s", setup.value, setup.err, completed, end)
		}
		release()
		wire.AwaitReply(t, jsAPI("CONSUMER.DELETE", "KV_"+bucket)+".")
	})
}

func TestAModernKVWatchAcceptsACreateReplyAfterTheOldNativeChildWait(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		const bucket = "until_watch_child"
		wire := newUntilWire(t)
		conn := wire.Connect(t)
		end := time.Now().Add(8 * time.Second)
		kv := openUntilWatchBucket(t, conn, bucket, testwait.Context(t), clock.DeadlineAt(end, true))
		held := wire.Hold(jsAPI("CONSUMER.CREATE", "KV_"+bucket) + ".")
		var completed time.Time
		setup := runCall(func() (*KeyWatcher, error) {
			watcher, err := kv.WatchKeys(testwait.Context(t), "key")
			completed = time.Now()
			return watcher, err
		})
		testwait.Receive(t, "the server's actual consumer-create reply to be withheld", held.Withheld())
		releaseAt := time.Now().Add(5100 * time.Millisecond)
		timer := time.AfterFunc(time.Until(releaseAt), held.Release)
		defer timer.Stop()
		testwait.Receive(t, "the modern watch to accept its real create reply after the old five-second child", setup.done)
		if setup.err != nil || setup.value == nil || completed.Before(releaseAt) || !completed.Before(end) {
			t.Fatalf("delayed watch setup = (%v, %v) at %s, want success after %s before %s", setup.value, setup.err, completed, releaseAt, end)
		}
		watcher := setup.value
		t.Cleanup(func() { _ = watcher.Stop() })
		if initial := testwait.Receive(t, "the delayed watch's empty initial marker", watcher.Updates()); initial != nil {
			t.Fatalf("initial delivery = %v, want the empty marker", initial)
		}
	})
}
