package bus

import (
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestARequestAnswersUnavailableOnceItsWindowsLifeEndsBeforeTheClientHearsOfTheLoss(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	client, err := ConnectOwningStream([]string{url})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	w := client.WindowUntil(nil).(*window)

	const subject = "notifications.role.request-life"
	item := contracts.Envelope{EventID: "evt-life", Source: "dispatch", SourceEventID: "src-life", Topic: subject, DedupeKey: "envoy.role.forward.dispatch-life", IssuedAt: contracts.NowMillis()}
	pending := w.Request(subject, item, RequestOptions{MsgID: ForwardMsgID("life", subject), Timeout: 24 * time.Hour})
	lifeOf(w.conn).end(nats.RECONNECTING)

	if err := testwait.Receive(t, "the answer of the Request whose window's life ended", pending); !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrNotAcknowledged) {
		t.Fatalf("a Request whose window's life ended returned %v, want ErrUnavailable", err)
	}
	if !client.Connected() {
		t.Fatal("control: the client lost its connection, so it heard of a loss; the row is a life that ended while the client heard nothing")
	}
}
