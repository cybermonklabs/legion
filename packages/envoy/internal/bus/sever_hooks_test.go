package bus

import (
	"errors"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

func TestConfirmMarkedByConfirmsThroughTheCallersFlush(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)})
	if err != nil {
		t.Fatalf("connect to the test's server: %v", err)
	}
	t.Cleanup(client.Close)
	written := client.MarkUnconfirmed()
	written()
	ended := errors.New("the caller's bound ended")
	var flushes int
	if client.ConfirmMarkedBy(func(*nats.Conn) error { flushes++; return ended }) {
		t.Error("ConfirmMarkedBy confirmed the marks although the caller's flush failed")
	}
	if !client.CarriesUnconfirmed() {
		t.Error("a failed flush cleared the mark of a write it had not confirmed")
	}
	var flushed error
	if !client.ConfirmMarkedBy(func(conn *nats.Conn) error {
		flushes++
		flushed = conn.FlushWithContext(testnats.Context(t))
		return flushed
	}) {
		t.Errorf("control: ConfirmMarkedBy did not confirm a taken write through the caller's flush (the flush answered %v)", flushed)
	}
	if client.CarriesUnconfirmed() {
		t.Error("control: a mark is left after a flush that confirmed every marked write")
	}
	if flushes != 2 {
		t.Errorf("ConfirmMarkedBy called the caller's flush %d times over two confirmations, want 2", flushes)
	}
}
