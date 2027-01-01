package bus

import (
	"context"
	"fmt"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestALostConnectionEndsOnlyTheRequestsItCutOff(t *testing.T) {
	t.Parallel()
	client, hold := heldClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	answered, err := RequestOnConnection(ctx, client, func(ctx context.Context) (string, error) { return "answer", nil })
	if err != nil || answered != "answer" {
		t.Fatalf("a request that answered returned %q, %v", answered, err)
	}
	conn := client.Connection()
	life, before := lifeOf(conn).current(), conn.Stats().Reconnects
	hold.Drop()
	testwait.Receive(t, "the life before the hold's drop to end at nats.go's report of the drop", life)
	waitForReconnect(t, conn, before)
	if _, err := RequestOnConnection(ctx, client, func(ctx context.Context) (*nats.StreamInfo, error) {
		return client.js.StreamInfo(Stream, nats.Context(ctx))
	}); err != nil {
		t.Fatalf("a request on the reconnected connection answered %v", err)
	}
}

func waitForReconnect(t *testing.T, conn *nats.Conn, before uint64) {
	t.Helper()
	testwait.Until(t, "control: nats.go to reconnect after the cut, with the reconnect counted", func() (string, bool) {
		status, reconnects := conn.Status(), conn.Stats().Reconnects
		return fmt.Sprintf("status %v, %d reconnect(s)", status, reconnects-before), status == nats.CONNECTED && reconnects != before
	})
}
