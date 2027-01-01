//go:build testhooks

package bus

import (
	"context"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
)

// TestADefiniteAskWhoseConnectionLockIsHeldAfterItsFlushGivesItsReplyAtOnce asks on a connection of
// DefiniteOn's own whose nats.go connection lock a writer takes as the ask's flush returns and holds to
// the end, as a write to a server that stopped reading holds it. The reply comes in all the same, since
// nats.go reads messages without that lock. DefiniteOn must give that reply well before the end of its
// context. It catches an ask that reads the connection's last error before the reply, or unsubscribes
// its reply subject before it returns, and a DefiniteOn that waits for the connection's close: each
// waits for the lock, and DefiniteOn gives no answer, or the answer only at the caller's deadline.
func TestADefiniteAskWhoseConnectionLockIsHeldAfterItsFlushGivesItsReplyAtOnce(t *testing.T) {
	_, url := testnats.Start(t)
	hold := testnats.StartHandshakeHold(t, url)
	responder := testnats.Connect(t, url)
	if _, err := responder.Subscribe("definite.held", func(m *nats.Msg) { _ = m.Respond([]byte("answered")) }); err != nil {
		t.Fatal(err)
	}
	if err := responder.Flush(); err != nil {
		t.Fatal(err)
	}
	dialed := make(chan *nats.Conn, 1)
	taken := make(chan error, 1)
	var release func()
	flushed := func(conn *nats.Conn) {
		select {
		case own := <-dialed:
			if own != conn {
				dialed <- own
				return
			}
		default:
			return
		}
		var err error
		release, err = hold.TakeWriteLock(conn)
		taken <- err
	}
	definiteAskFlushed.Store(&flushed)
	t.Cleanup(func() { definiteAskFlushed.Store(nil) })
	dial := func(ctx context.Context, settings nats.Option) (*nats.Conn, error) {
		nc, err := nats.Connect(url, settings)
		if err == nil {
			dialed <- nc
		}
		return nc, err
	}
	got := definiteWithin(t, connectBudget, dial, askFor("definite.held"))
	select {
	case err := <-taken:
		if err != nil {
			t.Fatalf("take the ask's connection lock after its flush: %v", err)
		}
		t.Cleanup(release)
	default:
		t.Fatal("the ask's flush returned on no connection of DefiniteOn's own")
	}
	if got.err != nil || got.reply == nil || string(got.reply.Data) != "answered" || got.took >= connectBudget/2 {
		t.Fatalf("the ask whose connection lock was held after its flush answered %v, %v after %s, want the reply within %s", got.reply, got.err, got.took, connectBudget/2)
	}
}
