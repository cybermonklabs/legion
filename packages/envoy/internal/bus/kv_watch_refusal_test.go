//go:build testhooks

package bus

import (
	"context"
	"errors"
	"regexp"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const watchRefusalBucket = "envoy_watch_refusal"

func watchRefusalCreate(name string, filter ...string) string {
	return jsAPI("CONSUMER.CREATE", append([]string{"KV_" + watchRefusalBucket, name}, filter...)...)
}

type watchBuilt struct {
	watcher jetstream.KeyWatcher
	err     error
}

type watchAnswer struct {
	watcher *KeyWatcher
	err     error
}

type heldWatch struct {
	jetstream.KeyValue
	started  chan struct{}
	released chan struct{}
	release  func()
	built    chan watchBuilt
}

func (h *heldWatch) hold(watch func() (jetstream.KeyWatcher, error)) (jetstream.KeyWatcher, error) {
	close(h.started)
	<-h.released
	watcher, err := watch()
	h.built <- watchBuilt{watcher: watcher, err: err}
	return watcher, err
}

func (h *heldWatch) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	return h.hold(func() (jetstream.KeyWatcher, error) { return h.KeyValue.Watch(ctx, keys, opts...) })
}

func (h *heldWatch) WatchFiltered(ctx context.Context, keys []string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	return h.hold(func() (jetstream.KeyWatcher, error) { return h.KeyValue.WatchFiltered(ctx, keys, opts...) })
}

// errorsHandled passes on each error of conn's error callback once the client has handled it: a
// refusal it passes on has reached every send open on conn.
func errorsHandled(t *testing.T, conn *nats.Conn) <-chan error {
	t.Helper()
	handle, passed := conn.ErrorHandler(), make(chan error, 16)
	conn.SetErrorHandler(func(nc *nats.Conn, sub *nats.Subscription, err error) {
		handle(nc, sub, err)
		passed <- err
	})
	return passed
}

func startHeldWatch(t *testing.T, deny string, watch func(context.Context, KeyValue) (*KeyWatcher, error)) (*Client, *heldWatch, <-chan watchAnswer, <-chan error) {
	t.Helper()
	seed, public := testnats.User(t)
	uri := testnats.StartNkeyDenied(t, public, deny)
	client, err := Connect([]string{uri}, answered(t, WithEnvironment(testnats.SeedOnly(seed)))...)
	if err != nil {
		t.Fatalf("connect the client: %v", err)
	}
	t.Cleanup(client.Close)
	handled := errorsHandled(t, client.Conn)
	ctx := testwait.Context(t)
	kv, err := EnsureKeyValue(ctx, client.Conn, client.JS(), &nats.KeyValueConfig{Bucket: watchRefusalBucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	released := make(chan struct{})
	held := &heldWatch{KeyValue: kv.WatchHandle(), started: make(chan struct{}), released: released, release: sync.OnceFunc(func() { close(released) }), built: make(chan watchBuilt, 1)}
	t.Cleanup(held.release)
	handle := NewKeyValue(kv.Legacy(), held, kv.Streams())
	watched := make(chan watchAnswer, 1)
	go func() {
		watcher, err := watch(ctx, handle)
		watched <- watchAnswer{watcher: watcher, err: err}
	}()
	select {
	case <-held.started:
	case got := <-watched:
		t.Fatalf("the watch answered before it reached its held construction: %v", got.err)
	case <-testwait.Context(t).Done():
		t.Fatal("the watch had not reached its held construction by the test's deadline")
	}
	return client, held, watched, handled
}

// awaitHandledRefusal waits until the client has handled the server's refusal of subject.
func awaitHandledRefusal(t *testing.T, handled <-chan error, subject string) {
	t.Helper()
	for {
		if got := testwait.Receive(t, "the client to handle the refusal of "+subject, handled); refusalOfSubject(got, subject) {
			return
		}
	}
}

func refuse(t *testing.T, client *Client, subject string) {
	t.Helper()
	if err := client.Conn.Publish(subject, nil); err != nil {
		t.Fatalf("publish to %s: %v", subject, err)
	}
	if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the publish to %s: %v", subject, err)
	}
}

func stopWatch(watcher jetstream.KeyWatcher) {
	_ = watcher.Stop()
	go DrainWatcher(watcher)
}

func watcherEnds(t *testing.T, watcher jetstream.KeyWatcher) bool {
	expired := testwait.Context(t).Done()
	for {
		select {
		case _, open := <-watcher.Updates():
			if !open {
				return true
			}
		case <-expired:
			return false
		}
	}
}

func TestAWatchIsAnsweredByItsOwnCreateAndNotByAnotherConsumersRefusal(t *testing.T) {
	t.Parallel()
	bucketKeys := "$KV." + watchRefusalBucket + "."
	other := watchRefusalCreate("unrelated", bucketKeys+"denied")
	for _, watch := range []struct {
		name       string
		call       func(context.Context, KeyValue) (*KeyWatcher, error)
		own, named string
		refused    *regexp.Regexp
	}{
		{
			name: "WatchKeys",
			call: func(ctx context.Context, kv KeyValue) (*KeyWatcher, error) {
				return kv.WatchKeys(ctx, "allowed")
			},
			own:     watchRefusalCreate("*", bucketKeys+"allowed"),
			named:   watchRefusalCreate("named", bucketKeys+"allowed"),
			refused: regexp.MustCompile(`Permissions Violation for Publish to "` + regexp.QuoteMeta(watchRefusalCreate("")) + `[^."]+` + regexp.QuoteMeta("."+bucketKeys+"allowed") + `"`),
		},
		{
			name: "WatchFilteredKeys",
			call: func(ctx context.Context, kv KeyValue) (*KeyWatcher, error) {
				return kv.WatchFilteredKeys(ctx, []string{"allowed.a", "allowed.b"})
			},
			own:     watchRefusalCreate("*"),
			named:   watchRefusalCreate("named"),
			refused: regexp.MustCompile(`Permissions Violation for Publish to "` + regexp.QuoteMeta(watchRefusalCreate("")) + `[^."]+"`),
		},
	} {
		t.Run(watch.name, func(t *testing.T) {
			t.Parallel()
			t.Run("no refusal", func(t *testing.T) {
				t.Parallel()
				_, held, answered, _ := startHeldWatch(t, other, watch.call)
				held.release()
				got := testwait.Receive(t, "the answer of the watch the grant allows", answered)
				if got.err != nil {
					t.Fatalf("a watch the grant allows = %v, want its watcher", got.err)
				}
				stopWatch(got.watcher)
			})

			t.Run("another consumer's create is refused", func(t *testing.T) {
				t.Parallel()
				client, held, answered, handled := startHeldWatch(t, other, watch.call)
				refuse(t, client, other)
				early := func(got watchAnswer) {
					held.release()
					if built := testwait.Receive(t, "what the watch's own create built", held.built); built.err == nil {
						stopWatch(built.watcher)
					}
					if got.err == nil {
						stopWatch(got.watcher)
					}
					t.Fatalf("the watch answered %v before its own create was sent, on the refusal of another consumer's create", got.err)
				}
				awaitHandledRefusal(t, handled, other)
				select {
				case got := <-answered:
					early(got)
				default:
				}
				held.release()
				got := testwait.Receive(t, "the watch's answer once its own create was let through", answered)
				if got.err != nil {
					t.Fatalf("a watch the grant allows = %v, want its watcher", got.err)
				}
				if built := testwait.Receive(t, "what the watch's own create built", held.built); built.watcher != got.watcher.KeyWatcher {
					t.Fatalf("the watch answered a watcher its own construction did not build")
				}
				stopWatch(got.watcher)
			})

			t.Run("its own create is refused", func(t *testing.T) {
				t.Parallel()
				_, held, answered, _ := startHeldWatch(t, watch.own, watch.call)
				held.release()
				got := testwait.Receive(t, "the answer of the watch whose own create the grant refuses", answered)
				// The watch's create names a consumer of its own choosing, which is not safe to send twice,
				// so the refusal it hears stays uncertain: the bus cannot tell it from the refusal of
				// another create of the same shape on the connection.
				if !errors.Is(got.err, ErrPublishUncertain) || errors.Is(got.err, ErrPublishDenied) {
					t.Fatalf("a watch whose own create the grant refuses = %v, want ErrPublishUncertain and no ErrPublishDenied", got.err)
				}
				if !watch.refused.MatchString(got.err.Error()) {
					t.Fatalf("the refused watch = %v, want it to name the refusal of its own create (%s)", got.err, watch.refused)
				}
			})

			t.Run("a create of its own shape is refused", func(t *testing.T) {
				t.Parallel()
				client, held, answered, handled := startHeldWatch(t, watch.named, watch.call)
				refuse(t, client, watch.named)
				awaitHandledRefusal(t, handled, watch.named)
				var got watchAnswer
				early := false
				select {
				case got = <-answered:
					early = true
				default:
				}
				held.release()
				if !early {
					got = testwait.Receive(t, "the watch's answer once its own create was let through", answered)
				}
				built := testwait.Receive(t, "what the watch's own create built", held.built)
				if built.err != nil {
					t.Fatalf("the watch's own create = %v, want it allowed: the grant refuses only the consumer named %q", built.err, "named")
				}
				if got.err == nil {
					if got.watcher.KeyWatcher != built.watcher {
						t.Fatalf("the watch answered a watcher its own construction did not build")
					}
					stopWatch(got.watcher)
					return
				}
				if !watcherEnds(t, built.watcher) {
					stopWatch(built.watcher)
					t.Fatalf("the watch answered %v, and the watcher its own create then built was still running at the test's deadline, with nobody holding it", got.err)
				}
			})
		})
	}
}
