package bus

import (
	"context"
	"log/slog"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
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
