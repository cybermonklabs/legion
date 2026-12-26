package bus

import (
	"context"
	"encoding/json"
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
	const bucket = "absolute_secondary"
	_, url := testnats.Start(t)
	seed := testnats.Connect(t, url)
	raw, err := seed.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	relay := testnats.StartUnansweredRelayOn(t, url, openSubject(bucket))
	conn := testnats.Connect(t, relay.URL())
	constructed := time.Now()
	end := constructed.Add(500 * time.Millisecond)
	js, err := JetStreamUntil(testwait.Context(t), conn, clock.DeadlineAt(end, true), nats.MaxWait(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	relay.PassThenDrop(1, 1)
	invoked := time.Now()
	opened := runCall(func() (KeyValue, error) { return OpenKeyValue(context.Background(), conn, js, bucket) })
	awaitSent(t, relay, 2, "the secondary modern bucket lookup after the legacy lookup answered")
	t.Logf("constructed=%s invoked=%s give-up=%s held=%s send=2", constructed.Format(time.RFC3339Nano), invoked.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano), openSubject(bucket))
	_, err = opened.await(t, "the secondary modern bucket lookup to end at the retained wall deadline")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the secondary bucket lookup answered %v, want context.DeadlineExceeded", err)
	}
	if time.Now().Before(end) || time.Now().After(end.Add(time.Second)) {
		t.Fatalf("the secondary lookup ended at %s, want the retained end %s", time.Now(), end)
	}
}

func TestAnOwnerlessLegacyKVRoundTripKeepsItsConstructorLifetime(t *testing.T) {
	t.Parallel()
	const bucket = "absolute_kv_lifetime"
	_, url := testnats.Start(t)
	hold := testnats.StartReplyHold(t, url)
	conn := testnats.Connect(t, hold.URL())
	raw, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	constructed := time.Now()
	end := constructed.Add(time.Second)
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
	held := hold.Hold(jsAPI("DIRECT.GET", "KV_"+bucket))
	invoked := time.Now()
	read := runCall(func() (nats.KeyValueEntry, error) { return kv.Legacy().Get("key") })
	testwait.Receive(t, "the retained legacy KV get's answer to be withheld", held.Withheld())
	t.Logf("constructed=%s invoked=%s give-up=%s held=%s", constructed.Format(time.RFC3339Nano), invoked.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano), jsAPI("DIRECT.GET", "KV_"+bucket))
	_, err = read.await(t, "the retained legacy KV get to end at its original wall deadline")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the retained legacy KV get answered %v, want context.DeadlineExceeded", err)
	}
	if time.Now().Before(end) || time.Now().After(end.Add(time.Second)) {
		t.Fatalf("the retained legacy KV get ended at %s, want %s", time.Now(), end)
	}
}

func openUntilWatchBucket(t *testing.T, conn *nats.Conn, bucket string, life context.Context, end clock.Deadline, opts ...jetstream.JetStreamOpt) KeyValue {
	t.Helper()
	raw, err := conn.JetStream(testnats.MaxWait(t))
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
	watch, err := streams.KeyValue(testnats.Context(t), bucket)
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
			const bucket = "until_watch_life"
			_, url := testnats.Start(t)
			hold := testnats.StartReplyHold(t, url)
			conn := testnats.Connect(t, hold.URL())
			constructor, cancelConstructorLife := context.WithCancel(testwait.Context(t))
			defer cancelConstructorLife()
			watching, cancelWatching := context.WithCancel(testwait.Context(t))
			defer cancelWatching()
			constructed := time.Now()
			end := constructed.Add(time.Second)
			kv := openUntilWatchBucket(t, conn, bucket, constructor, clock.DeadlineAt(end, true))
			invoked := time.Now()
			watcher, err := kv.WatchKeys(watching, "key")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = watcher.Stop() })
			if initial := testwait.Receive(t, "the empty watch's initial delivery marker", watcher.Updates()); initial != nil {
				t.Fatalf("initial delivery = %v, want the empty marker", initial)
			}
			passed, cancelPassed := context.WithDeadline(testwait.Context(t), end)
			defer cancelPassed()
			<-passed.Done()
			seed := testnats.Connect(t, url)
			raw, err := seed.JetStream(testnats.MaxWait(t))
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
			entry := testwait.Receive(t, "a KV update after the temporary setup end", watcher.Updates())
			if entry == nil || string(entry.Value()) != "after setup end" {
				t.Fatalf("the successful watcher lost its lifetime after setup: %v", entry)
			}
			deleted := hold.WatchReply(jsAPI("CONSUMER.DELETE", "KV_"+bucket) + ".")
			if cancelConstructor {
				cancelConstructorLife()
			} else {
				cancelWatching()
			}
			testwait.Receive(t, "the canceled watch's native consumer delete to be answered", deleted)
			drained := runCall(func() (struct{}, error) { DrainWatcher(watcher); return struct{}{}, nil })
			_, _ = drained.await(t, "the canceled watch's updates channel to close")
			t.Logf("constructed=%s invoked=%s give-up=%s cancellation=%s update-after-G=true native-delete-answered=true", constructed.Format(time.RFC3339Nano), invoked.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano), name)
		})
	}
}

func TestAModernKVWatchDisposesSetupThatCompletesAfterItsWallEnd(t *testing.T) {
	t.Parallel()
	const bucket = "until_watch_late"
	create := jsAPI("CONSUMER.CREATE", "KV_"+bucket) + "."
	_, url := testnats.Start(t)
	hold := testnats.StartReplyHold(t, url)
	conn := testnats.Connect(t, hold.URL())
	replied, released := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	t.Cleanup(release)
	var once sync.Once
	constructed := time.Now()
	end := constructed.Add(time.Second)
	kv := openUntilWatchBucket(t, conn, bucket, testwait.Context(t), clock.DeadlineAt(end, true), jetstream.WithClientTrace(&jetstream.ClientTrace{
		ResponseReceived: func(subject string, _ []byte, _ nats.Header) {
			if strings.HasPrefix(subject, create) {
				once.Do(func() { close(replied); <-released })
			}
		},
	}))
	forwarded := hold.WatchReply(create)
	invoked := time.Now()
	setup := runCall(func() (*KeyWatcher, error) { return kv.WatchKeys(context.Background(), "key") })
	testwait.Receive(t, "the real server's consumer-create answer to cross the reply relay", forwarded)
	testwait.Receive(t, "the modern watch to hold its received create reply before returning its resource", replied)
	watcher, err := setup.await(t, "the modern watch setup to return at its retained wall end")
	if watcher != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("abandoned watch setup = watcher %v error %v, want nil and context.DeadlineExceeded", watcher, err)
	}
	deleted := hold.WatchReply(jsAPI("CONSUMER.DELETE", "KV_"+bucket) + ".")
	release()
	testwait.Receive(t, "the successful late watch's consumer delete to be answered", deleted)
	t.Logf("constructed=%s invoked=%s give-up=%s held=%s late-native-delete-answered=true", constructed.Format(time.RFC3339Nano), invoked.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano), create)
}

func TestAModernKVWatchAcceptsACreateReplyAfterTheOldNativeChildWait(t *testing.T) {
	t.Parallel()
	const bucket = "until_watch_child"
	create := jsAPI("CONSUMER.CREATE", "KV_"+bucket) + "."
	_, url := testnats.Start(t)
	hold := testnats.StartReplyHold(t, url)
	conn := testnats.Connect(t, hold.URL())
	seed := testnats.Connect(t, url)
	constructed := time.Now()
	end := constructed.Add(8 * time.Second)
	kv := openUntilWatchBucket(t, conn, bucket, testwait.Context(t), clock.DeadlineAt(end, true))
	actual := make(chan *nats.Msg, 1)
	observer, err := seed.Subscribe("_INBOX.>", func(msg *nats.Msg) {
		var reply struct {
			Stream string `json:"stream_name"`
			Name   string `json:"name"`
		}
		if json.Unmarshal(msg.Data, &reply) == nil && reply.Stream == "KV_"+bucket && reply.Name != "" {
			select {
			case actual <- msg:
			default:
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = observer.Unsubscribe() }()
	if err := seed.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	held := hold.Hold(create)
	invoked := time.Now()
	setup := runCall(func() (*KeyWatcher, error) { return kv.WatchKeys(testwait.Context(t), "key") })
	testwait.Receive(t, "the real consumer-create reply to be withheld", held.Withheld())
	reply := testwait.Receive(t, "the independent connection to capture the real server's create reply", actual)
	replayed := make(chan error, 1)
	timer := time.AfterFunc(time.Until(invoked.Add(5100*time.Millisecond)), func() {
		hold.Release()
		replayed <- seed.Publish(reply.Subject, reply.Data)
	})
	defer timer.Stop()
	watcher, err := setup.await(t, "the modern watch to accept its create reply after the old five-second child")
	if err != nil {
		t.Fatalf("the delayed real consumer-create reply was rejected: %v", err)
	}
	t.Cleanup(func() { _ = watcher.Stop() })
	if err := testwait.Receive(t, "the real create reply to be replayed once without resending the create", replayed); err != nil {
		t.Fatal(err)
	}
	if initial := testwait.Receive(t, "the delayed watch's empty initial marker", watcher.Updates()); initial != nil {
		t.Fatalf("initial delivery = %v, want the empty marker", initial)
	}
	t.Logf("constructed=%s invoked=%s give-up=%s held=%s reply-delayed=5.1s", constructed.Format(time.RFC3339Nano), invoked.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano), create)
}
