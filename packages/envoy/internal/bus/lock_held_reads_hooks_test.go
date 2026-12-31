//go:build testhooks

package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
)

func TestALockHeldRequestOnAnUnownedConnectionAnswersTheLossWhenItsWatchWaitsForNatsLock(t *testing.T) {
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	unowned := testnats.Connect(t, hold.URL())
	subject, responder, counted := answeringSubject(t, "unowned-watch")
	t.Cleanup(func() { heldStateReadBegins.Store(nil) })

	ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
	defer cancel()
	call, proceed := stopBeforeRead(t, func(seam func()) {
		begins := func(conn *nats.Conn) {
			if conn == unowned {
				seam()
			}
		}
		heldStateReadBegins.Store(&begins)
	}, func() error {
		_, err := RequestConfirmedMsgOnConn(WithLockHeld(ctx), unowned, &nats.Msg{Subject: subject, Data: []byte("{}")})
		return err
	})
	release := hold.HoldWriteLockUnfrozen(t, unowned)
	proceed()
	err := answeredWhileHeld(t, unowned, "a request on a connection no client owns whose watch waits for nats.go's lock", call)
	if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || ctx.Err() != nil {
		t.Errorf("the request on a connection no client owns answered %v (unsent: %t, ctx: %v) while nats.go's lock held its watch, want ErrRequestLostWithConnection, unsent, while ctx runs", err, RequestUnsent(err), ctx.Err())
	}
	release()
	if reached := requestsReached(t, unowned, responder, counted); reached != 0 {
		t.Errorf("the request answered unsent and %d request(s) reached the responder's subject", reached)
	}
}

func TestALockHeldConsumerUpdateAnswersTheLossWhenItsVersionReadWaitsForNatsLock(t *testing.T) {
	client, hold := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour))
	conn := client.Connection()
	t.Cleanup(func() { heldStateReadBegins.Store(nil) })

	ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
	defer cancel()
	release, call := heldReconnectRead(t, hold, conn, func(seam func()) {
		begins := func(read *nats.Conn) {
			if read == conn {
				seam()
			}
		}
		heldStateReadBegins.Store(&begins)
	}, func() error {
		_, err := client.UpdateExistingConsumer(WithLockHeld(ctx), Stream, nats.ConsumerConfig{Durable: "lock-held-version-read"})
		return err
	})
	err := answeredWhileHeld(t, conn, "a consumer update whose version read waits for nats.go's lock", call)
	if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || ctx.Err() != nil {
		t.Errorf("the consumer update answered %v (unsent: %t, ctx: %v) while nats.go's lock held its read of the server's version, want ErrRequestLostWithConnection, unsent, while ctx runs", err, RequestUnsent(err), ctx.Err())
	}
	release()
}

func TestAConsumerUpdateEndsWithItsContextWhileNatsLockHoldsItsVersionRead(t *testing.T) {
	client, hold := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour))
	conn := client.Connection()
	t.Cleanup(func() { heldStateReadBegins.Store(nil) })

	ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
	defer cancel()
	call, proceed := stopBeforeRead(t, func(seam func()) {
		begins := func(read *nats.Conn) {
			if read == conn {
				seam()
			}
		}
		heldStateReadBegins.Store(&begins)
	}, func() error {
		_, err := client.UpdateExistingConsumer(ctx, Stream, nats.ConsumerConfig{Durable: "bounded-version-read"})
		return err
	})
	release := hold.HoldWriteLockUnfrozen(t, conn)
	proceed()
	cancel()
	err := answeredWhileHeld(t, conn, "a consumer update whose version read waits for nats.go's lock as its caller cancels it", call)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("the consumer update answered %v while nats.go's lock held its read of the server's version, want its caller's cancel", err)
	}
	release()
}
