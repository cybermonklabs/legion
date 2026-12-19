package bus

import (
	"context"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A request that answers before its connection is lost keeps its answer: the loss of the
// connection afterwards changes nothing it returned, and a request made on the reconnected
// connection is bound to the new connection's life, not the one that ended.
func TestALostConnectionEndsOnlyTheRequestsItCutOff(t *testing.T) {
	t.Parallel()
	client, hold := heldClient(t)
	// No shared wait: the parent of the row's own deadline (ownWait), 5 s before its give-up.
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	answered, err := RequestOnConnection(ctx, client, func(ctx context.Context) (string, error) { return "answer", nil })
	if err != nil || answered != "answer" {
		t.Fatalf("a request that answered returned %q, %v", answered, err)
	}
	conn := client.Connection()
	life, before := lifeOf(conn).current(), conn.Stats().Reconnects
	hold.Drop()
	// The request below is made on the reconnected connection, in the life after the drop, so the
	// row waits for nats.go's own reads of both: its report of the drop has ended the life before
	// it, which a request made until then would be bound to and cut off with, and it has
	// reconnected since. client.Connected's flag reads neither: only the connection's callbacks move
	// it, after nats.go's report of the drop, so it can still read the connection up from before it.
	testwait.Receive(t, "the life before the hold's drop to end at nats.go's report of the drop", life)
	waitForReconnect(t, conn, before)
	if _, err := RequestOnConnection(ctx, client, func(ctx context.Context) (*nats.StreamInfo, error) {
		return client.js.StreamInfo(Stream, nats.Context(ctx))
	}); err != nil {
		t.Fatalf("a request on the reconnected connection answered %v", err)
	}
}
