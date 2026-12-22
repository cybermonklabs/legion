package bus

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

// smallMaxPayload is the max payload of the server this file starts: far under the 1 MiB default,
// so the message its row measures is about 64 KiB, the bound plus one byte and the envelope's
// fields. It is kvchunktest.MaxPayload's value, written out because that package imports this one.
const smallMaxPayload = 64 << 10

// The size checks bound a fresh read of the connection's max payload and fall back to the
// installed connection's last answered limit when a reconnect holds nats.go's lock. The hold
// waits for the reconnect's CONNECT and verifies that both checks answer inside that same
// attempt, while the lock is still held.
// A check that waited for the lock answers only once the attempt ends at the client's connect
// timeout, so the subtest fails on the lock's state, and the row then fails on the checks by name:
// they waited for nats.go's connection lock. The verdict reads the lock's own state and the hold's
// counts, never how long a call took; AnswersWithinAttempt's one wall-clock bound is its 30 s guard
// against a call that never answers.
func TestTheSizeChecksAnswerWhileAReconnectHoldsTheConnectionLock(t *testing.T) {
	t.Parallel()
	_, server := testnats.StartConfig(t, "max_payload: "+strconv.Itoa(smallMaxPayload)+"\njetstream {}\n", []string{"-js"}, true)
	hold := testnats.StartHandshakeHold(t, server)
	client, err := Connect([]string{hold.URL()}, WithName(t.Name()), startDeadline(t))
	if err != nil {
		t.Fatalf("connect through the handshake hold: %v", err)
	}
	// nats.go's Close waits for its connection lock, which a held handshake holds, so the hold is
	// released and the proxy restored before the client closes (heldHandshakeClient).
	t.Cleanup(client.Close)
	t.Cleanup(hold.Restore)
	t.Cleanup(hold.Release)
	if maxPayload := client.maxPayload.Load(); maxPayload != smallMaxPayload {
		t.Fatalf("UNKNOWN: the connected client keeps a max payload of %d, want the server's %d", maxPayload, smallMaxPayload)
	}
	const topic = contracts.RoleTopicPrefix + "held-handshake"
	big := sizeEnvelope(topic, strings.Repeat("p", smallMaxPayload+1))
	conn := client.Connection()

	hold.HoldReconnect(t, conn)
	var answers []error
	if !t.Run("within the held attempt", func(t *testing.T) {
		answers = hold.AnswersWithinAttempt(t, conn, "a size check of a message past the max payload",
			func() error { return client.TooLargeToPublish(big) },
			func() error { return client.PublishCoreContext(context.Background(), topic, big) })
	}) {
		t.Fatal("the size checks waited for nats.go's connection lock: they did not both answer within the reconnect attempt that held it, as the subtest above reads")
	}
	for i, err := range answers {
		if !errors.Is(err, ErrTooLarge) {
			t.Errorf("size check %d answered %v while the reconnect held the lock, want ErrTooLarge", i+1, err)
		}
	}
}

// A client held to a max payload under its server's (WithMaxPayloadCap) stays held to it while a
// reconnect holds nats.go's connection lock. There the size checks cannot read the connection's
// answer and fall back to the last limit the installed connection reported, the server's own, and
// the cap holds that limit as it holds an answered one: a message past the cap and within the
// server's max payload is refused by the cap before the hold, as its control, and inside the held
// attempt alike, each refusal naming the cap. The row reads the hold's state as its sibling does
// (AnswersWithinAttempt), never how long a call took.
func TestTheMaxPayloadCapHoldsWhileAReconnectHoldsTheConnectionLock(t *testing.T) {
	t.Parallel()
	const payloadCap = smallMaxPayload / 2
	_, server := testnats.StartConfig(t, "max_payload: "+strconv.Itoa(smallMaxPayload)+"\njetstream {}\n", []string{"-js"}, true)
	hold := testnats.StartHandshakeHold(t, server)
	client, err := Connect([]string{hold.URL()}, WithName(t.Name()), WithMaxPayloadCap(payloadCap), startDeadline(t))
	if err != nil {
		t.Fatalf("connect through the handshake hold: %v", err)
	}
	// As in TestTheSizeChecksAnswerWhileAReconnectHoldsTheConnectionLock, the hold is released and
	// the proxy restored before the client closes (heldHandshakeClient).
	t.Cleanup(client.Close)
	t.Cleanup(hold.Restore)
	t.Cleanup(hold.Release)
	if maxPayload := client.maxPayload.Load(); maxPayload != smallMaxPayload {
		t.Fatalf("UNKNOWN: the connected client keeps a max payload of %d, want the server's %d", maxPayload, smallMaxPayload)
	}
	const topic = contracts.RoleTopicPrefix + "held-cap"
	between := sizeEnvelope(topic, strings.Repeat("p", payloadCap+1))
	if size := int64(len(mustEncode(t, between))); size >= smallMaxPayload {
		t.Fatalf("UNKNOWN: the message takes %d bytes, want it within the server's %d, so only the cap refuses it", size, smallMaxPayload)
	}
	requireCapped := func(when string, answers ...error) {
		t.Helper()
		for i, err := range answers {
			var refusal *MessageTooLargeError
			if !errors.As(err, &refusal) || refusal.MaxPayload != payloadCap {
				t.Errorf("size check %d answered %v %s, want ErrTooLarge naming the cap's max payload of %d", i+1, err, when, payloadCap)
			}
		}
	}
	requireCapped("before the hold", client.TooLargeToPublish(between), client.PublishCoreContext(context.Background(), topic, between))
	if t.Failed() {
		t.FailNow()
	}
	conn := client.Connection()

	hold.HoldReconnect(t, conn)
	var answers []error
	if !t.Run("within the held attempt", func(t *testing.T) {
		answers = hold.AnswersWithinAttempt(t, conn, "a size check of a message past the cap",
			func() error { return client.TooLargeToPublish(between) },
			func() error { return client.PublishCoreContext(context.Background(), topic, between) })
	}) {
		t.Fatal("the size checks waited for nats.go's connection lock: they did not both answer within the reconnect attempt that held it, as the subtest above reads")
	}
	requireCapped("while the reconnect held the lock", answers...)
}
