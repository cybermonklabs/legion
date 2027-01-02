package bus_test

import (
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAWindowRequestRefusesAForwardWithoutAMsgID(t *testing.T) {
	t.Parallel()
	client, err := bus.ConnectOwningStream([]string{testnats.URL(t)})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	subject := contracts.LegacyAgentSubject("ses_unnamed_request")

	item := contracts.Envelope{
		EventID:        "evt_unnamed_request",
		Source:         "agent",
		SourceEventID:  "src_unnamed_request",
		Topic:          "notifications.role.unnamed-request",
		DedupeKey:      "publish.unnamed-request",
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "a request with no Nats-Msg-Id",
	}
	answered := client.WindowUntil(nil).Request(subject, item, bus.RequestOptions{Timeout: 2 * time.Second})
	if err := testwait.Receive(t, "the unnamed request to be answered", answered); !errors.Is(err, bus.ErrNoForwardMsgID) || !errors.Is(err, bus.ErrRefused) {
		t.Fatalf("an unnamed request answered %v, want ErrNoForwardMsgID and ErrRefused", err)
	}
	info, err := client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	if stored := info.State.Subjects[subject]; stored != 0 {
		t.Fatalf("the stream holds %d copies on %s after a refused request, want 0", stored, subject)
	}
}
