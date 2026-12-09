package bus

import (
	"errors"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnExactStoredMessageReadReturnsAbsenceOrTheCompleteRecord(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx := testwait.Context(t)
	const subject = KeptTopicPrefix + "withdrawn.PRIV.lead-reviewer.42"
	if _, found, err := client.ExactStoredMessage(ctx, subject); err != nil || found {
		t.Fatalf("empty exact read: found=%t err=%v", found, err)
	}
	ack, err := client.PublishRetained(ctx, subject, []byte(`{"kind":"withdrawn"}`), "exact-record")
	if err != nil {
		t.Fatal(err)
	}
	stored, found, err := client.ExactStoredMessage(ctx, subject)
	if err != nil || !found || stored.Sequence != ack.Sequence || stored.Subject != subject || stored.MsgID != "exact-record" || stored.Time.IsZero() || string(stored.Data) != `{"kind":"withdrawn"}` {
		t.Fatalf("complete exact read: %+v found=%t err=%v", stored, found, err)
	}
	if _, found, err := client.ExactStoredMessage(ctx, subject+"0"); err != nil || found {
		t.Fatalf("unrelated exact subject: found=%t err=%v", found, err)
	}
	if _, _, err := client.ExactStoredMessage(ctx, KeptTopicPrefix+">"); err == nil {
		t.Fatal("exact lookup accepted a wildcard scan")
	}
	if err := client.JS().DeleteStream(Stream); err != nil {
		t.Fatal(err)
	}
	if _, found, err := client.ExactStoredMessage(ctx, subject); !errors.Is(err, nats.ErrStreamNotFound) || found {
		t.Fatalf("unreadable stream became absence: found=%t err=%v", found, err)
	}
}
