package bus

import (
	"context"
	"errors"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
)

// natsgoClosedAnswer is the answer nats.go gives a request its connection's close or forced
// reconnect cut off (clearPendingRequestCalls closes the request's reply channel).
var natsgoClosedAnswer = nats.ErrConnectionClosed

// The same answer read while the connection is still connected and has not reconnected since the
// request's life began is a handle's of a connection the client replaced, and stays nats.go's: a
// caller reads it as lasting rather than retrying it for ever.
//
// The control is this row with every close answer read as lost: it fails.
func TestACloseAnswerInTheRequestsOwnRunStaysNatsGos(t *testing.T) {
	t.Parallel()
	client, err := Connect([]string{testnats.URL(t)})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	_, finish := client.bindRequest(ctx)
	if got := finish(natsgoClosedAnswer); errors.Is(got, ErrRequestLostWithConnection) || !errors.Is(got, nats.ErrConnectionClosed) {
		t.Fatalf("a close answer read with the reconnect count unchanged answered %v, want nats.go's %v", got, natsgoClosedAnswer)
	}
}
