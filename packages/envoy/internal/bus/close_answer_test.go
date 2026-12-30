//go:build testhooks

package bus

import (
	"context"
	"errors"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func waitForNatsStatus(t *testing.T, conn *nats.Conn, what string, want func(nats.Status) bool) {
	t.Helper()
	testwait.Until(t, "nats.go's status of the connection to be "+what, func() (nats.Status, bool) {
		status := conn.Status()
		return status, want(status)
	})
}

var natsgoClosedAnswer = nats.ErrConnectionClosed

func TestARequestAForcedReconnectCutOffIsLostOnceTheConnectionIsBack(t *testing.T) {
	t.Parallel()
	gate := newLifeEndHold()
	client, err := Connect([]string{testnats.URL(t)}, withLifeEndGate(gate.gate))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	t.Cleanup(gate.release)
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	_, finish := client.bindRequest(ctx)
	conn := client.Connection()
	if err := conn.ForceReconnect(); err != nil {
		t.Fatalf("force a reconnect: %v", err)
	}
	testwait.Receive(t, "the forced reconnect to reach the end of the request's life", gate.held)
	waitForNatsStatus(t, conn, "connected again after the forced reconnect", func(s nats.Status) bool { return s == nats.CONNECTED })
	got := finish(natsgoClosedAnswer)
	gate.release()
	if !errors.Is(got, ErrRequestLostWithConnection) {
		t.Fatalf("a request a forced reconnect answered %v, read once the connection was connected again and before its life ended, answered %v, want ErrRequestLostWithConnection", natsgoClosedAnswer, got)
	}
}

func TestAReadThatAForcedReconnectCutsHearsOfItAtOnceAndAnswersWhenAskedAgain(t *testing.T) {
	t.Parallel()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	client, err := Connect([]string{hold.URL()})
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	const bucket = "envoy_forced_reconnect_read"
	kv := heldBucket(t, client, bucket)
	revision, err := kv.Put("key", []byte("value"))
	if err != nil {
		t.Fatalf("write the key: %v", err)
	}
	read := func() (string, error) {
		entry, err := kv.GetRevisionFromLeader(testwait.Context(t), "key", revision)
		if err != nil {
			return "", err
		}
		return string(entry.Value()), nil
	}
	held := heldNow(hold, jsAPI("STREAM.MSG.GET", "KV_"+bucket))
	answers := runHeld(func() error { _, err := read(); return err })
	awaitWithheld(t, "a read whose own limit is the test's give-up", held, noFlush, answers)
	conn := client.Connection()
	if err := conn.ForceReconnect(); err != nil {
		t.Fatalf("force a reconnect: %v", err)
	}
	if err := testwait.Receive(t, "the read that the forced reconnect cut", answers); !errors.Is(err, ErrRequestLostWithConnection) {
		t.Fatalf("the read that the forced reconnect cut answered %v, want ErrRequestLostWithConnection", err)
	}
	hold.Release()
	waitForNatsStatus(t, conn, "connected again after the forced reconnect", func(s nats.Status) bool { return s == nats.CONNECTED })
	if value, err := read(); err != nil || value != "value" {
		t.Fatalf("the read asked again = %q, %v; want the value", value, err)
	}
}
