package bus_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAStoredPublishNATSDeniesIsAnsweredAtTheDenial(t *testing.T) {
	t.Parallel()
	const topic = "notifications.dispatch.issue.ACME-1.message.created"
	seed, public := testnats.User(t)
	uri := testnats.StartNkeyGranted(t, public, "$JS.API.>", "_INBOX.>").URL
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t, bus.WithEnvironment(testnats.SeedOnly(seed)), bus.WithPublishAcknowledgementClock(clocktest.New(time.Unix(0, 0))))...)
	if err != nil {
		t.Fatalf("connect as the granted user: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	envelope := contracts.Envelope{
		EventID:       "evt-stored-denied",
		Source:        "dispatch",
		SourceEventID: "source-stored-denied",
		Topic:         topic,
		DedupeKey:     "publish.stored.denied",
		IssuedAt:      contracts.NowMillis(),
	}

	testwait.Returns(t, "the denied stored publish to be answered", func() {
		_, err = client.PublishStoredAck(context.Background(), topic, envelope, "")
	})
	if !errors.Is(err, bus.ErrPublishDenied) || !errors.Is(err, natsgo.ErrPermissionViolation) {
		t.Fatalf("denied stored publish returned %v, want ErrPublishDenied wrapping the permissions violation", err)
	}
	if errors.Is(err, bus.ErrUnacknowledged) {
		t.Fatalf("denied stored publish returned %v, which says the stream may hold a message the grant refused", err)
	}
	if !strings.Contains(err.Error(), `Permissions Violation for Publish to "`+topic+`"`) {
		t.Fatalf("denied stored publish error %q does not carry the server's violation for %s", err, topic)
	}
}
