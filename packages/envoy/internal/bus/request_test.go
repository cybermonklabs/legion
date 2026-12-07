//go:build infra8447pending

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
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	answered, err := Request(ctx, client, func(ctx context.Context) (string, error) { return "answer", nil })
	if err != nil || answered != "answer" {
		t.Fatalf("a request that answered returned %q, %v", answered, err)
	}
	hold.Drop()
	testwait.Until(t, "the client to read its connection connected after the hold's drop (the last read is whether it read connected)", func() (bool, bool) {
		connected := client.Connected()
		return connected, connected
	})
	for {
		_, err := Request(ctx, client, func(ctx context.Context) (*nats.StreamInfo, error) {
			return client.js.StreamInfo(Stream, nats.Context(ctx))
		})
		if err == nil {
			break
		}
		// A request made between nats.go's reconnect and the end of the life it cut off can be
		// that life's; its retry is the one on the new connection.
		if !Reconnected(ctx, err) {
			t.Fatalf("a request on the reconnected connection answered %v", err)
		}
	}
}
