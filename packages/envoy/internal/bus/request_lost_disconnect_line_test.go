package bus

import (
	"context"
	"log/slog"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type heldDisconnectLine struct {
	release chan struct{}
	once    sync.Once
}

func (h *heldDisconnectLine) Enabled(context.Context, slog.Level) bool { return true }

func (h *heldDisconnectLine) Handle(_ context.Context, record slog.Record) error {
	if record.Message == "envoy nats disconnected" {
		h.once.Do(func() { <-h.release })
	}
	return nil
}

func (h *heldDisconnectLine) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *heldDisconnectLine) WithGroup(string) slog.Handler { return h }

func TestALostRequestFailsAtTheDropWhileTheDisconnectLineIsHeld(t *testing.T) {
	t.Parallel()
	const (
		bucket = "envoy_read_lost_under_held_disconnect_line"
		key    = "ses_read_lost_under_held_disconnect_line"
	)
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.DIRECT.GET.KV_"+bucket+".$KV."+bucket+"."+key)
	h := &heldDisconnectLine{release: make(chan struct{})}
	client, js := lostRelayedJetStream(t, relay, WithLogger(slog.New(h)))
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })
	t.Cleanup(func() { close(h.release) })
	kv, err := EnsureKeyValue(t.Context(), client.Conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	if _, err := kv.Put(key, []byte("row")); err != nil {
		t.Fatalf("write the key the row reads: %v", err)
	}

	relay.RequireLost(t, client.Conn, "a KV read whose disconnect line is held", ErrRequestLostWithConnection, func(ctx context.Context) error {
		_, _, err := BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.Get(key) })
		return err
	})
	requireCallbacksPastAHeldLine(t, relay, client)
}

func lostRelayedJetStream(t *testing.T, relay *testnats.UnansweredRelay, options ...ConnectOption) (*Client, nats.JetStreamContext) {
	t.Helper()
	client, err := Connect([]string{relay.URL()}, options...)
	if err != nil {
		t.Fatalf("connect the client whose connection the read goes out on: %v", err)
	}
	t.Cleanup(client.Close)
	js, err := client.Conn.JetStream(nats.MaxWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open JetStream through the relay: %v", err)
	}
	return client, js
}

func requireCallbacksPastAHeldLine(t *testing.T, relay *testnats.UnansweredRelay, client *Client) {
	t.Helper()
	relay.Cut()
	testwait.Until(t, "the client's disconnect callback to mark it down while its held line is not yet written", func() (bool, bool) {
		up := client.Connected()
		return up, !up
	})
	relay.Restore()
	testwait.Until(t, "the client's reconnect callback to mark it up again while its held line is not yet written", func() (bool, bool) {
		up := client.Connected()
		return up, up
	})
}
