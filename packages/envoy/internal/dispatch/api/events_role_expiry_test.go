package api

import (
	"context"
	"net/http"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/testwait"
)

type eventExpiryTransport struct{}

func (eventExpiryTransport) Connected() bool                                   { return true }
func (eventExpiryTransport) ConnectionChanged() <-chan struct{}                { return nil }
func (transport eventExpiryTransport) WindowUntil(func() time.Time) bus.Sender { return transport }
func (eventExpiryTransport) Probe(time.Duration) error                         { return nil }
func eventTransportAcknowledged() <-chan error {
	answer := make(chan error, 1)
	answer <- nil
	return answer
}
func (eventExpiryTransport) PublishAsync(contracts.Envelope) <-chan error {
	return eventTransportAcknowledged()
}
func (eventExpiryTransport) PublishStoredAsync(string, contracts.Envelope, string) <-chan error {
	return eventTransportAcknowledged()
}
func (eventExpiryTransport) Request(string, contracts.Envelope, bus.RequestOptions) <-chan error {
	return eventTransportAcknowledged()
}
func (eventExpiryTransport) NextStoredMessage(context.Context, string, uint64) (bus.StoredMessage, error) {
	return bus.StoredMessage{}, natsgo.ErrMsgNotFound
}
func (eventExpiryTransport) ReadKeptRoleCursor(context.Context, string) (bus.StoredKeptRoleCursor, error) {
	return bus.StoredKeptRoleCursor{}, nil
}
func (eventExpiryTransport) StreamID(context.Context) (string, error) { return "r3-expiry-stream", nil }

func (f *eventsFixture) writeRoleExpiryProducer(t *testing.T, tour *routeTour) {
	t.Helper()
	comment := createThreadComment(t, tour.handler, eventsIssue, map[string]any{"body": "A role's original retained event."}, "alice")
	eventID := eventsScalar[int64](t, f.database, "the real comment awaiting a role", `select id from events where type = 'comment.created' and payload->>'id' = $1 order by id desc limit 1`, comment.ID)
	if _, err := f.database.Pool.Exec(t.Context(), `
		insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at)
		values ($1, 'r3-absent-role', 1, 1, $2, now() - interval '2 hours', now() - interval '1 hour')
	`, eventID, strconv.FormatInt(eventID, 10)); err != nil {
		t.Fatal(err)
	}
	f.observeWriter(t, "Outbox.Run/expiredCopyGone", []string{"role.undelivered"}, func() {
		transport := eventExpiryTransport{}
		publisher := outbox.New(outbox.Deps{
			Store: f.database, Broker: f.broker, Listen: f.database.Pool.Listener,
			Publisher: transport, KeptLanes: transport,
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			publisher.Run(ctx)
		}()
		testwait.Until(t, "the real outbox to record its missing expired copy", func() (int64, bool) {
			count := eventsScalar[int64](t, f.database, "the real role.undelivered record", `select count(*) from events where type = 'role.undelivered' and payload->>'event_id' = $1`, strconv.FormatInt(eventID, 10))
			return count, count == 1
		})
		cancel()
		testwait.Receive(t, "the outbox expiry service to stop", done)
	})
	response := dispatchRequest(t, tour.handler, http.MethodGet, "/api/v1/comments/"+comment.ID, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("the real expiry lost its original comment: %d %s", response.Code, response.Body.String())
	}
}
