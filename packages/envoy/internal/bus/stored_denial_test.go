package bus_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A stored publish under a message id is sent again on a connection of its own, whose refusal is its
// own: it is denied, and the stream holds nothing. One with no message id cannot be sent again, so a
// refusal of its subject leaves it uncertain, and the stream may hold it (INFRA-10477).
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

	for _, row := range []struct {
		name, msgID string
		denied      bool
	}{
		{name: "a publish under a message id", msgID: "stored-denied", denied: true},
		{name: "a publish with no message id", msgID: ""},
	} {
		testwait.Returns(t, "the refused stored publish to be answered", func() {
			_, err = client.PublishStoredAck(context.Background(), topic, envelope, row.msgID)
		})
		if !strings.Contains(fmt.Sprint(err), `Permissions Violation for Publish to "`+topic+`"`) {
			t.Fatalf("%s: refused stored publish error %v does not carry the server's violation for %s", row.name, err, topic)
		}
		if row.denied {
			if !errors.Is(err, bus.ErrPublishDenied) || !errors.Is(err, natsgo.ErrPermissionViolation) || errors.Is(err, bus.ErrUnacknowledged) {
				t.Fatalf("%s: denied stored publish returned %v, want ErrPublishDenied wrapping the permissions violation, and not ErrUnacknowledged", row.name, err)
			}
			continue
		}
		if !errors.Is(err, bus.ErrPublishUncertain) || !errors.Is(err, bus.ErrUnacknowledged) || errors.Is(err, bus.ErrPublishDenied) {
			t.Fatalf("%s: refused stored publish returned %v, want ErrPublishUncertain and ErrUnacknowledged, and not ErrPublishDenied", row.name, err)
		}
	}
}
