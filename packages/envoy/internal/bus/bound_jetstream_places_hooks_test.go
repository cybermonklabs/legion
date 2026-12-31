//go:build testhooks

package bus

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type watchHold struct {
	armed            atomic.Bool
	reached, release chan struct{}
	hold, let        sync.Once
}

func newWatchHold() *watchHold {
	return &watchHold{reached: make(chan struct{}), release: make(chan struct{})}
}

func (h *watchHold) option() ConnectOption {
	return clientOption(func(o *connectOpts) { o.jetStreamWatchTaken = h.held })
}

func (h *watchHold) held() {
	if !h.armed.Load() {
		return
	}
	h.hold.Do(func() {
		close(h.reached)
		<-h.release
	})
}

func (h *watchHold) letGo() { h.let.Do(func() { close(h.release) }) }

func watchHeldClient(t *testing.T, hold *watchHold) (*Client, *testnats.Proxy) {
	t.Helper()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	client, err := ConnectOwningStream([]string{proxy.URL()}, WithReplicas(1),
		WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour), hold.option())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	t.Cleanup(proxy.Restore)
	t.Cleanup(hold.letGo)
	return client, proxy
}

func dropUnderTheHold(t *testing.T, client *Client, proxy *testnats.Proxy, hold *watchHold) {
	t.Helper()
	testwait.Receive(t, "the goroutine beside the call to read the connection connected and reach its hold", hold.reached)
	life := followedLife(client.Connection())
	if life == nil {
		t.Fatal("control: nothing follows the connection at the hold, though the call took its life before it began")
	}
	changed := client.ConnectionChanged()
	proxy.Cut()
	testwait.Receive(t, "the life the connection had at the hold to end at the drop", life)
	testwait.Receive(t, "the client's connection event for the drop", changed)
	hold.letGo()
}

func TestAFirstWatchedRequestWhoseWatchIsTakenAfterTheDropIsLostAtTheDrop(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		forgotten bool
	}{
		{"the client's install follows the connection", false},
		{"nothing follows the connection yet", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hold := newWatchHold()
			subject := contracts.LegacyAgentSubject("ses_first_watched")
			client, proxy := watchHeldClient(t, hold)
			arrived := jetStreamPlaceArrivals(t, subject)
			conn := client.Connection()
			if follows := followsOf(conn); follows != 1 {
				t.Fatalf("control: the client's install followed its connection %d times before its first watched request, want 1", follows)
			}
			if row.forgotten {
				forgetLife(conn)
			}
			js, err := JetStreamOn(conn)
			if err != nil {
				t.Fatal(err)
			}
			ctx := testwait.Context(t)
			proxy.FreezeServerReplies()
			answered := make(chan jetStreamPlaceAnswer, 1)
			hold.armed.Store(true)
			go func() {
				_, err := js.Publish(subject, []byte("stored"), nats.Context(ctx))
				answered <- jetStreamPlaceAnswer{err: err, at: time.Now()}
			}()
			awaitJetStreamPlaceSend(t, answered, arrived, "the publish to reach the server while its reply is frozen")
			dropUnderTheHold(t, client, proxy, hold)
			got := testwait.Receive(t, "the publish's answer", answered)
			if !errors.Is(got.err, ErrRequestLostWithConnection) {
				t.Fatalf("the connection's first watched request answered %v, want ErrRequestLostWithConnection", got.err)
			}
			if conn.IsConnected() {
				t.Error("the loss answered only after the connection was back, want it still down")
			}
		})
	}
}

type boundedOnAnswer struct {
	answered bool
	err      error
}

// A call BoundedOn or BoundedOnConnection waits for is lost at a drop after its send even when the
// goroutine beside it takes the connection's watch only after the drop: that watch's life began
// after the drop and never ends while the link is cut, so the call is waited for beside the life
// its caller took before the call began (boundedBeside, watchBefore). The row holds the goroutine
// beside the call as it is about to take the watch, once the call's request has reached the server,
// which never answers it, and cuts the link (dropUnderTheHold). The call must answer
// ErrRequestLostWithConnection, unanswered, with the connection still down, not the test's
// deadline.
//
// The control for each row is a wait that takes no life before the call: the watch it takes
// follows the life the drop began, and the call waits out the test's deadline (testwait.Context).
func TestACallBoundedOnWhoseWatchIsTakenAfterTheDropIsLostAtTheDrop(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		wait func(ctx context.Context, client *Client, kv KeyValue, call func() (*nats.Msg, error)) (*nats.Msg, bool, error)
	}{
		{"BoundedOn", func(ctx context.Context, _ *Client, kv KeyValue, call func() (*nats.Msg, error)) (*nats.Msg, bool, error) {
			return BoundedOn(ctx, kv, call)
		}},
		{"BoundedOnConnection", func(ctx context.Context, client *Client, _ KeyValue, call func() (*nats.Msg, error)) (*nats.Msg, bool, error) {
			return BoundedOnConnection(ctx, client, call)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hold := newWatchHold()
			subject := "test.bounded_beside.unanswered." + row.name
			client, proxy := watchHeldClient(t, hold)
			kv, err := EnsureKeyValue(testwait.Context(t), client.Connection(), client.JS(), &nats.KeyValueConfig{Bucket: "envoy_bounded_beside_drop_" + row.name, Storage: nats.MemoryStorage})
			if err != nil {
				t.Fatalf("open the bucket: %v", err)
			}
			arrived := jetStreamPlaceArrivals(t, subject)
			conn := client.Connection()
			ctx := testwait.Context(t)
			answers := make(chan boundedOnAnswer, 1)
			hold.armed.Store(true)
			go func() {
				_, answered, err := row.wait(ctx, client, kv, func() (*nats.Msg, error) { return conn.RequestWithContext(ctx, subject, nil) })
				answers <- boundedOnAnswer{answered, err}
			}()
			testwait.Receive(t, "the call's request to reach the server", arrived)
			dropUnderTheHold(t, client, proxy, hold)
			got := testwait.Receive(t, "the call's answer", answers)
			if got.answered || !errors.Is(got.err, ErrRequestLostWithConnection) {
				t.Fatalf("the call answered %v, answered %t, want ErrRequestLostWithConnection, unanswered", got.err, got.answered)
			}
			if conn.IsConnected() {
				t.Error("the loss answered only after the connection was back, want it still down")
			}
		})
	}
}
