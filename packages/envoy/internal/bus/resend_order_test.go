package bus

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARequestTheDropEndedIsSentAgainOnlyOnceItsConnectionIsBack(t *testing.T) {
	t.Parallel()
	rig := newStateRig(t, testnats.URL(t))
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	held := rig.hold.Hold(stateSubject)
	first := make(chan stateAnswer, 1)
	go func() {
		_, err := rig.client.requestConfirmed(ctx, stateSubject, nil)
		first <- stateAnswer{err: err}
	}()
	awaitBefore(t, first, held.Withheld(), "the hold to withhold the request's reply")
	awaitBefore(t, first, held.Flushed(), "the hold to forward the PONG of the request's flush")
	rig.hold.Cut()
	defer rig.hold.Restore()
	lost := testwait.Receive(t, "the answer of the request the drop ended", first).err
	if !errors.Is(lost, ErrRequestLostWithConnection) {
		t.Fatalf("the request the drop ended answered %v, want ErrRequestLostWithConnection", lost)
	}

	rig.sends.Arm(0)
	send := rig.proxy.Withhold(stateSubject, "")
	defer send.Release()
	waits := rig.client.reconnectWaits.Load()
	again := make(chan stateAnswer, 1)
	go func() {
		if !Reconnected(ctx, lost) {
			again <- stateAnswer{err: fmt.Errorf("Reconnected reported false for %w", lost)}
			return
		}
		reply, err := rig.client.requestConfirmed(ctx, stateSubject, nil)
		if err != nil {
			again <- stateAnswer{err: err}
			return
		}
		again <- stateAnswer{value: reply.Data}
	}()
	testwait.Until(t, "the retry to wait for the connection (the last read is the client's count of its waits)", func() (uint64, bool) {
		select {
		case got := <-again:
			t.Fatalf("the retry answered %q, %v while the connection was down, want it waiting for the connection", got.value, got.err)
		default:
		}
		count := rig.client.reconnectWaits.Load()
		return count, count > waits
	})
	select {
	case <-send.Held():
		t.Fatal("the retry's send reached the proxy while the connection was down, before the reconnect")
	default:
	}
	if sent := rig.sends.Sent(); sent != 0 {
		t.Fatalf("the server had %d sends of the retry while the connection was down, want none", sent)
	}

	rig.hold.Restore()
	awaitBefore(t, again, send.Held(), "the retry's send once the connection is back")
	send.Release()
	got := testwait.Receive(t, "the answer of the retry once the connection was back", again)
	if got.err != nil || string(got.value) != stateValue {
		t.Fatalf("the retry answered %q, %v once the connection was back, want the reply, %q", got.value, got.err, stateValue)
	}
	if sent := rig.sends.Sent(); sent != 1 {
		t.Fatalf("the server had %d sends of the retry once the connection was back, want one", sent)
	}
}
