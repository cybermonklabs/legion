package bus

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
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
// ReconnectWait (1 s), after which nats.go dials the server again, and inside the 0.8 s to 2.8 s a
// reconnect line's write took on a builds node whose I/O pressure was up (807147406's message).
const disconnectLineHold = 2 * time.Second

// A KV read waited for through BoundedOn, lost with its connection, fails with
// ErrRequestLostWithConnection within lostRequestAfterReconnect of the reconnect while the
// client's `envoy nats disconnected` line takes disconnectLineHold to write. nats.go runs a
// connection's callbacks one after another on one goroutine, and DisconnectedErrCB writes that line
// before it returns, so a reconnect that comes while the line is still being written is reported
// only once the write ends: the read waits for the disconnect line as it waited for the reconnect
// line before 807147406.
func TestALostRequestFailsAtTheReconnectWhileTheDisconnectLineIsHeld(t *testing.T) {
	// Not parallel: the read must fail within 500 ms of the reconnect it times.
	const (
		bucket = "envoy_read_lost_under_held_disconnect_line"
		key    = "ses_read_lost_under_held_disconnect_line"
	)
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.DIRECT.GET.KV_"+bucket+".$KV."+bucket+"."+key)
	client, err := Connect([]string{relay.URL()}, WithLogger(slog.New(&heldDisconnectLine{hold: disconnectLineHold})))
	if err != nil {
		t.Fatalf("connect the client whose connection the read goes out on: %v", err)
	}
	t.Cleanup(client.Close)
	js, err := client.Conn.JetStream(nats.MaxWait(RequestTimeout))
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
}
