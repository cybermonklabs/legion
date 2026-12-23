package bus

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// A core publish (PublishCoreContext) made under a context its caller marks as made under a lock
// (WithLockHeld), while the hub holds the handshake of the client's reconnect, sends nothing and
// answers the loss, unsent, while the handshake is still held: its wait for the connection reads
// the connection's status within ConnLockWait (connForRequest), where nats.go's own Status waits
// for its connection lock, which the handshake holds. A caller that held its lock across a wait for
// the reconnect would hold it for the whole handshake.
//
// The control is PublishCoreContext waiting in ensureConnWithContext: the publish gives no answer
// while the handshake is held, and answers its own deadline's end as a wait for a reconnect.
func TestAMarkedCorePublishDuringAHeldHandshakeAnswersAtOnce(t *testing.T) {
	t.Parallel()
	client, hold := proxiedClient(t)
	awaitHeld(t, hold.Hold())
	ctx, cancel := context.WithTimeout(WithLockHeld(context.Background()), ownWait(t))
	defer cancel()
	const subject = "envoy.marked.core"
	err := client.PublishCoreContext(ctx, subject, contracts.Envelope{Topic: subject, Source: "test"})
	if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) {
		t.Fatalf("a core publish made under a lock during the held handshake answered %v (unsent: %t), want ErrRequestLostWithConnection, unsent", err, RequestUnsent(err))
	}
	select {
	case <-hold.Ended():
		t.Fatal("the core publish answered only once the held handshake had ended")
	default:
	}
}
