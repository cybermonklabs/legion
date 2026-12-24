package bus

import (
	"context"
	"log/slog"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
)

// heldDisconnectLine is a slog handler whose write of the client's first `envoy nats disconnected`
// line waits until release is closed, as a write that waits on its sink (a file under write-back,
// a full pipe) does. Every other record returns at once.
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

// A KV read waited for through BoundedOn, lost with its connection, fails with
// ErrRequestLostWithConnection at the drop, before any reconnect (relay.RequireLost),
// while the client's `envoy nats disconnected` line is held in its logger's handler until the row
// ends. The loss is reported from nats.go's status listener, not from a callback (connWatch,
// lifeOf), so the read fails at the drop whatever the callbacks do. The held line is for the
// callbacks: nats.go runs a connection's callbacks one after another on one goroutine, so a
// disconnect callback that wrote its line there, not through the connection's writer
// (callbackLines), would hold the reconnect's callback until the row's end. So the row then
// requires the callbacks to run behind the held line (requireCallbacksPastAHeldLine).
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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	// Cleanups run last-registered first, so the held line is let go before the bucket's delete
	// and the client's Close, and no write the row held outlives it.
	t.Cleanup(func() { close(h.release) })
	kv, err := EnsureKeyValue(t.Context(), client.Conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	kv, err := EnsureKeyValue(t.Context(), client.Conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
=======
	testnats.CreateKeyValueOn(t, client.Conn, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	kv, err := OpenKeyValueAtStart(t.Context(), client.Conn, js, bucket)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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
