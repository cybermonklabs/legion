package bus

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// rowEndLine is the message of the line recordsHandedBefore hands a writer after a row's callbacks.
const rowEndLine = "the lines the row's callbacks handed over end here"

// recordsHandedBefore hands lines, the writer a row gave the callbacks it called, one line of its
// own naming the connection name, waits until logs holds that line, and returns every record of
// logs that names name and came before it, oldest first. One writer writes its lines one at a
// time, in the order they were handed over (callbackLines), so once that line is written every
// line the callbacks handed over before it is written too, and a row that compares what this
// returns with what it wants exactly fails on a line too many.
func recordsHandedBefore(t *testing.T, lines *callbackLines, logs *capturedLogs, name string) []map[string]any {
	t.Helper()
	lines.hand(slog.LevelInfo, rowEndLine, slog.String("name", name))
	return testwait.Until(t, fmt.Sprintf("the writer of %s to write the line handed after the row's callbacks", name), func() ([]map[string]any, bool) {
		var before []map[string]any
		for _, record := range logs.records(t) {
			if record["name"] != name {
				continue
			}
			if record["msg"] == rowEndLine {
				return before, true
			}
			before = append(before, record)
		}
		return nil, false
	})
}

// heldConnectionLines is a log handler that, once holding is set, holds every record it is handed:
// each Handle closes entered, once, and then waits until release is closed, as a write that waits on
// its sink (a file under write-back, a full pipe) does. Before holding is set it writes nothing and
// returns at once, so a line of the row's setup, written on the row's own goroutine, does not hold
// the setup: a start's request the server leaves unanswered for its wait is sent again with a WARN
// line (sentAgain), and that line, held until the row's cleanup, held the bucket's open until the
// test binary's deadline. It takes records at INFO and above, as slog's handlers do by default.
type heldConnectionLines struct {
	entered chan struct{}
	enter   sync.Once
	release chan struct{}
	holding atomic.Bool
}

func (h *heldConnectionLines) Enabled(_ context.Context, level slog.Level) bool {
	return level >= slog.LevelInfo
}

func (h *heldConnectionLines) Handle(context.Context, slog.Record) error {
	if !h.holding.Load() {
		return nil
	}
	h.enter.Do(func() { close(h.entered) })
	<-h.release
	return nil
}

func (h *heldConnectionLines) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *heldConnectionLines) WithGroup(string) slog.Handler { return h }

// A KV read waited for through BoundedOn, lost with its connection, fails with
// ErrRequestLostWithConnection at the drop, and so no later than lostRequestAfterReconnect after
// the reconnect, while every line the client writes from the read on is held in its logger's
// handler (heldConnectionLines): the disconnect's, the reconnect's and any other. nats.go runs every
// callback of a connection on one goroutine, one after another, so a line any callback wrote
// there would hold every callback behind it, the reconnect's among them, for as long as the write
// waited on its sink. The row's setup writes its lines as they come, since it waits on them itself.
func TestALostRequestFailsAtTheDropWhileEveryConnectionLineIsHeld(t *testing.T) {
	// Not parallel: the read must fail within 500 ms of the reconnect it times.
	const (
		bucket = "envoy_read_lost_under_every_held_line"
		key    = "ses_read_lost_under_every_held_line"
	)
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.DIRECT.GET.KV_"+bucket+".$KV."+bucket+"."+key)
	h := &heldConnectionLines{entered: make(chan struct{}), release: make(chan struct{})}
	client, err := Connect([]string{relay.URL()}, answered(t, WithLogger(slog.New(h)))...)
	if err != nil {
		t.Fatalf("connect the client whose connection the read goes out on: %v", err)
	}
	t.Cleanup(client.Close)
	// No shared wait: a per-send wait; EnsureKeyValue goes on past a send left unanswered.
	js, err := client.Conn.JetStream(nats.MaxWait(RequestTimeout))
	if err != nil {
		t.Fatalf("open JetStream through the relay: %v", err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })
	// Cleanups run last-registered first, so the held lines are let go before the bucket's delete
	// and the client's Close, and no write the row held outlives it.
	t.Cleanup(func() { close(h.release) })
	kv, err := EnsureKeyValue(testwait.Context(t), client.Conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	// The put is setup the row needs answered, so it waits to the row's give-up (rowWait), not the
	// ten seconds of the context EnsureKeyValue was handed.
	if _, err := kv.PutWithin(rowWait(t), key, []byte("row")); err != nil {
		t.Fatalf("write the key the row reads: %v", err)
	}

	h.holding.Store(true)
	requireLostWithTheConnection(t, relay, client.Connection(), "a KV read whose connection's every line is held", func(ctx context.Context) error {
		_, _, err := BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.Get(key) })
		return err
	})

	// The client wrote a line through this handler, which holds it until the row's cleanup, so the
	// read failed while the line was not yet written.
	testwait.Receive(t, "the client's first line through its logger, which the handler holds", h.entered)
}

// firstLineHeld is a log handler that keeps every record it is handed, in order, and holds the
// first in Handle, closing entered, until release is closed.
type firstLineHeld struct {
	entered chan struct{}
	release chan struct{}
	mu      sync.Mutex
	records []slog.Record
}

func (h *firstLineHeld) Enabled(context.Context, slog.Level) bool { return true }

func (h *firstLineHeld) Handle(_ context.Context, record slog.Record) error {
	h.mu.Lock()
	h.records = append(h.records, record.Clone())
	first := len(h.records) == 1
	h.mu.Unlock()
	if first {
		close(h.entered)
		<-h.release
	}
	return nil
}

func (h *firstLineHeld) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *firstLineHeld) WithGroup(string) slog.Handler { return h }

// written is every record handed to h so far, in order.
func (h *firstLineHeld) written() []slog.Record {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]slog.Record(nil), h.records...)
}

// attrOf is the value of record's attribute key, and whether it has one.
func attrOf(record slog.Record, key string) (slog.Value, bool) {
	var value slog.Value
	found := false
	record.Attrs(func(attr slog.Attr) bool {
		if attr.Key == key {
			value, found = attr.Value, true
			return false
		}
		return true
	})
	return value, found
}

// A connection's writer of callback lines holds at most callbackLineBound lines, the one it is
// writing among them. With its first line held in the handler and more lines handed over than the
// bound, it writes every line up to the bound, in the order they were handed over, and then one
// WARN that names the connection and counts the lines it dropped. A line handed over once the
// writer has written them all is written too.
func TestAConnectionsLinesPastTheWritersBoundAreDroppedAndCounted(t *testing.T) {
	t.Parallel()
	const (
		name = "callback-lines-bound-test"
		over = 3
	)
	h := &firstLineHeld{entered: make(chan struct{}), release: make(chan struct{})}
	lines := newCallbackLines(slog.New(h), name)
	lines.hand(slog.LevelInfo, "line", slog.Int("n", 0))
	testwait.Receive(t, "the writer to take its first line", h.entered)
	for n := 1; n < callbackLineBound+over; n++ {
		lines.hand(slog.LevelInfo, "line", slog.Int("n", n))
	}
	close(h.release)

	written := testwait.Until(t, "the WARN of the dropped lines", func() ([]slog.Record, bool) {
		written := h.written()
		return written, len(written) > 0 && written[len(written)-1].Message == callbackLinesDropped
	})
	if len(written) != callbackLineBound+1 {
		t.Fatalf("the writer wrote %d records, want the %d lines up to its bound and one WARN", len(written), callbackLineBound)
	}
	for n, record := range written[:callbackLineBound] {
		value, ok := attrOf(record, "n")
		if record.Message != "line" || record.Level != slog.LevelInfo || !ok || value.Int64() != int64(n) {
			t.Fatalf("record %d is %s %q with n=%v, want the INFO line handed over as number %d", n, record.Level, record.Message, value, n)
		}
	}
	warning := written[callbackLineBound]
	named, _ := attrOf(warning, "name")
	dropped, _ := attrOf(warning, "dropped")
	if warning.Level != slog.LevelWarn || named.String() != name || dropped.Int64() != over {
		t.Fatalf("the last record is %s %q naming %q with dropped=%v, want a WARN naming %q with dropped=%d", warning.Level, warning.Message, named, dropped, name, over)
	}

	lines.hand(slog.LevelInfo, "after")
	testwait.Until(t, "the line handed over once the writer was idle", func() (int, bool) {
		written := h.written()
		return len(written), len(written) == callbackLineBound+2 && written[len(written)-1].Message == "after"
	})
}
