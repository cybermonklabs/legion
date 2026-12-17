package bus

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldDisconnectLine is a slog handler whose write of the client's first `envoy nats disconnected`
// line takes hold, as a write that waits on its sink (a file under write-back, a full pipe) does.
// Every other record returns at once.
type heldDisconnectLine struct {
	hold time.Duration
	once sync.Once
}

func (h *heldDisconnectLine) Enabled(context.Context, slog.Level) bool { return true }

func (h *heldDisconnectLine) Handle(_ context.Context, record slog.Record) error {
	if record.Message == "envoy nats disconnected" {
		h.once.Do(func() { time.Sleep(h.hold) })
	}
	return nil
}

func (h *heldDisconnectLine) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *heldDisconnectLine) WithGroup(string) slog.Handler { return h }

// disconnectLineHold is how long the row's disconnect line takes to write: past the client's
// ReconnectWait (1 s), after which nats.go dials the server again, so the reconnect comes while
// the line is still being written.
const disconnectLineHold = 2 * time.Second

// A KV read waited for through BoundedOn, lost with its connection, fails with
// ErrRequestLostWithConnection at the drop, and so no later than lostRequestAfterReconnect after
// the reconnect, while the client's `envoy nats disconnected` line takes disconnectLineHold to
// write. nats.go runs a connection's callbacks one after another on one goroutine, so a line
// written there would hold the reconnect's callback behind it until the write ended.
// DisconnectedErrCB hands its line to the connection's writer (callbackLines) and returns, so the
// reconnect is reported while the line is still held.
func TestALostRequestFailsAtTheDropWhileTheDisconnectLineIsHeld(t *testing.T) {
	// Not parallel: the read must fail within 500 ms of the reconnect it times.
	const (
		bucket = "envoy_read_lost_under_held_disconnect_line"
		key    = "ses_read_lost_under_held_disconnect_line"
	)
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.DIRECT.GET.KV_"+bucket+".$KV."+bucket+"."+key)
	client, err := Connect([]string{relay.URL()}, answered(t, WithLogger(slog.New(&heldDisconnectLine{hold: disconnectLineHold})))...)
	if err != nil {
		t.Fatalf("connect the client whose connection the read goes out on: %v", err)
	}
	t.Cleanup(client.Close)
	// No shared wait: once nats.go ends an unanswered send at this wait, EnsureKeyValue sends a
	// create again (sentAgain) and reads the stream back after an update, sending it again only if
	// the stream does not hold it (updateStream).
	js, err := client.Conn.JetStream(nats.MaxWait(RequestTimeout))
	if err != nil {
		t.Fatalf("open JetStream through the relay: %v", err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })
	kv, err := EnsureKeyValue(testwait.Context(t), client.Conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	// The put is setup the row needs answered, so it waits to the row's give-up (rowWait), not the
	// ten seconds of the context EnsureKeyValue was handed.
	if _, err := kv.PutWithin(rowWait(t), key, []byte("row")); err != nil {
		t.Fatalf("write the key the row reads: %v", err)
	}

	requireLostWithTheConnection(t, relay, client.Connection(), "a KV read whose disconnect line is held", func(ctx context.Context) error {
		_, _, err := BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.Get(key) })
		return err
	})
}
