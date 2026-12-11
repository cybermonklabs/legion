package bus

import (
	"context"
	"log/slog"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldDisconnectLine is a slog handler whose write of the client's `envoy nats disconnected` line
// closes entered, once, and then takes hold until release is closed, as a write that waits on its
// sink (a file under write-back, a full pipe) does. Every other record, and that line once release
// is closed, returns at once.
type heldDisconnectLine struct {
	entered chan struct{}
	enter   sync.Once
	release chan struct{}
}

func (h *heldDisconnectLine) Enabled(context.Context, slog.Level) bool { return true }

func (h *heldDisconnectLine) Handle(_ context.Context, record slog.Record) error {
	if record.Message == "envoy nats disconnected" {
		h.enter.Do(func() { close(h.entered) })
		<-h.release
	}
	return nil
}

func (h *heldDisconnectLine) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *heldDisconnectLine) WithGroup(string) slog.Handler { return h }

// A KV read waited for through BoundedOn, lost with its connection, fails with
// ErrRequestLostWithConnection within lostRequestAfterReconnect of the reconnect while the
// client's `envoy nats disconnected` line is held in its logger's handler (heldDisconnectLine)
// until the row's cleanup, after its verdict, however late the reconnect comes. nats.go runs a
// connection's callbacks one after another on one goroutine, so a line written there would hold
// the reconnect's report, and the connection watch the read waits under, until the write ended.
// DisconnectedErrCB hands its line to the connection's writer (callbackLines) and returns, so the
// reconnect is reported while the line is still held.
func TestALostRequestFailsAtTheReconnectWhileTheDisconnectLineIsHeld(t *testing.T) {
	// Not parallel: the read must fail within 500 ms of the reconnect it times.
	const (
		bucket = "envoy_read_lost_under_held_disconnect_line"
		key    = "ses_read_lost_under_held_disconnect_line"
	)
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.DIRECT.GET.KV_"+bucket+".$KV."+bucket+"."+key)
	h := &heldDisconnectLine{entered: make(chan struct{}), release: make(chan struct{})}
	client, err := Connect([]string{relay.URL()}, answered(t, WithLogger(slog.New(h)), WithReconnectWait(shortReconnectWait))...)
	if err != nil {
		t.Fatalf("connect the client whose connection the read goes out on: %v", err)
	}
	t.Cleanup(client.Close)
	// Cleanups run last-registered first, so the held line is let go before the client's Close, and
	// no write stays held past the row.
	t.Cleanup(func() { close(h.release) })
	js, err := client.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream through the relay: %v", err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })
	kv, err := EnsureKeyValue(t.Context(), client.Conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	if _, err := kv.Put(key, []byte("row")); err != nil {
		t.Fatalf("write the key the row reads: %v", err)
	}

	requireLostWithTheConnection(t, relay, client.Connection(), "a KV read whose disconnect line is held", func(ctx context.Context) error {
		_, _, err := BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.Get(key) })
		return err
	})

	// The client wrote its disconnect line through this handler, which holds it until the row's
	// cleanup, so the read failed while the line was not yet written.
	testwait.Receive(t, "the client's envoy nats disconnected line to reach its held handler", h.entered)
}
