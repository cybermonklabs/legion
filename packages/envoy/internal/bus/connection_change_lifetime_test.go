package bus

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // HoldStalledWrite inspects all goroutine stacks to find the stalled transport write.
func TestConnectionChangedRemainsUsableWhileAReaderHoldsTheClientLock(t *testing.T) {
	testnats.RequireSocketQueues(t)
	client, hold := heldHandshakeClient(t)
	conn := client.Connection()
	release := hold.HoldStalledWrite(t, conn)
	defer release()
	if t.Failed() {
		return
	}
	id, returned := callExitClose(t, func() { _ = client.ResendRefusedCore() })
	awaitExitCloseFrame(t, id, ".(*Conn).Status(", returned)
	var changed <-chan struct{}
	testnats.AnswersWithin(t, time.Second, "connection-event admission without the held client or NATS lock", func() error {
		changed = client.ConnectionChanged()
		return nil
	})
	testnats.RequireLockHeld(t, conn)
	testnats.AnswersWithin(t, time.Second, "connection-event publication without the held client or NATS lock", func() error {
		client.connectionChanged()
		return nil
	})
	testwait.Receive(t, "the admitted connection event to close while the resource reader stays held", changed)
	var next <-chan struct{}
	testnats.AnswersWithin(t, time.Second, "the next connection-event admission while the same reader is held", func() error {
		next = client.ConnectionChanged()
		return nil
	})
	select {
	case <-next:
		t.Fatal("the next connection event reused the already-closed generation")
	default:
	}
	awaitExitCloseFrame(t, id, ".(*Conn).Status(", returned)
	release()
	testwait.Receive(t, "the actual client-lock reader to return after the stalled write is released", returned)
}
