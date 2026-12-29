package bus

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

const smallMaxPayload = 64 << 10

func TestTheSizeChecksAnswerWhileAReconnectHoldsTheConnectionLock(t *testing.T) {
	t.Parallel()
	_, server := testnats.StartConfig(t, "max_payload: "+strconv.Itoa(smallMaxPayload)+"\njetstream {}\n", []string{"-js"}, true)
	hold := testnats.StartHandshakeHold(t, server)
	client, err := Connect([]string{hold.URL()}, WithName(t.Name()))
	if err != nil {
		t.Fatalf("connect through the handshake hold: %v", err)
	}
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

func TestTheMaxPayloadCapHoldsWhileAReconnectHoldsTheConnectionLock(t *testing.T) {
	t.Parallel()
	const payloadCap = smallMaxPayload / 2
	_, server := testnats.StartConfig(t, "max_payload: "+strconv.Itoa(smallMaxPayload)+"\njetstream {}\n", []string{"-js"}, true)
	hold := testnats.StartHandshakeHold(t, server)
	client, err := Connect([]string{hold.URL()}, WithName(t.Name()), WithMaxPayloadCap(payloadCap))
	if err != nil {
		t.Fatalf("connect through the handshake hold: %v", err)
	}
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
