//go:build testhooks

package bus

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAWindowsPinIsNotHeldAcrossAHeldHandshake(t *testing.T) {
	t.Parallel()
	pinsAgain := func(t *testing.T, client *Client, hold *testnats.HandshakeHold) {
		t.Helper()
		heard := heardReconnects(client)
		hold.Release()
		testwait.Receive(t, "control: the client to hear of its reconnect once the hold is released", heard)
		w := client.WindowUntil(nil).(*window)
		if err := firstSend(t, w, "control: a new window's first send to pin the connection once the client heard of its reconnect"); err != nil {
			t.Fatalf("control: send 1 of a new window, once the client heard of its reconnect, answered %v, want nil", err)
		}
		if err := w.pinToSend(context.Background()); err != nil {
			t.Fatalf("control: send 2 of a new window, once the client heard of its reconnect, answered %v, want nil", err)
		}
	}

	t.Run("pinned before the hold", func(t *testing.T) {
		client, hold := heldHandshakeClient(t, WithWindowClock(clocktest.Held()))
		w := client.WindowUntil(nil).(*window)
		if err := firstSend(t, w, "control: the window's first send to pin the connection before the hold"); err != nil {
			t.Fatalf("control: the window's first send could not pin the connection before the hold: %v", err)
		}
		hold.HoldReconnectUntilEnded(t, w.conn)
		probe := func() error { return w.Probe(time.Second) }
		send := func() error { return w.pinToSend(context.Background()) }
		answers := hold.AnswersWithinAttempt(t, w.conn, "a send or probe of the pinned window", send, send, probe)
		for i, err := range answers {
			if !errors.Is(err, ErrUnavailable) {
				t.Errorf("a send or probe of the pinned window %d answered %v while the handshake was held, want ErrUnavailable", i+1, err)
			}
		}
		pinsAgain(t, client, hold)
	})

	t.Run("first send during the hold", func(t *testing.T) {
		client, hold := heldHandshakeClient(t, WithWindowClock(clocktest.Held()))
		if err := firstSend(t, client.WindowUntil(nil).(*window), "control: a window's first send to pin the connection before the hold"); err != nil {
			t.Fatalf("control: a window could not pin the connection before the hold: %v", err)
		}
		conn := client.Connection()
		hold.HoldReconnectUntilEnded(t, conn)
		w := client.WindowUntil(nil).(*window)
		var waits atomic.Int64
		count := func() { waits.Add(1) }
		w.connectionWaitEntered.Store(&count)
		answers := make(chan error, 2)
		for range 2 {
			go func() { answers <- w.pin(context.Background(), time.Minute) }()
		}
		testwait.Until(t, "both first sends to reach their wait for a connection (pinFirst) while the handshake is held, so they wait side by side", func() (string, bool) {
			select {
			case err := <-answers:
				t.Fatalf("a first send answered %v before both first sends had reached their wait for a connection: they did not wait side by side", err)
			default:
			}
			n := waits.Load()
			return fmt.Sprintf("%d of two first sends reached it; one still waiting behind the other on the window's pin", n), n >= 2
		})
		select {
		case err := <-answers:
			t.Fatalf("a first send answered %v while the handshake was held, want it still waiting for a connection", err)
		default:
		}
		testnats.RequireLockHeld(t, conn)
		hold.Release()
		for send := range 2 {
			if err := testwait.Receive(t, fmt.Sprintf("first send %d to answer once the hold is released", send+1), answers); err != nil {
				t.Errorf("first send %d answered %v once the hold was released, want nil", send+1, err)
			}
		}
	})
}
