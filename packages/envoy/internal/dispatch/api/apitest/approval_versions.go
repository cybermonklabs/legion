//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// EventDelivery is one published event's notify flag and the destinations the outbox recorded.
type EventDelivery struct {
	Notify       bool
	Destinations []string
}

func EventDeliveries(t *testing.T, database *store.Store, eventType, id string) []EventDelivery {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	wake := hubtest.Wakes(t, database, events.EventsChannel)[0]
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: database, Publisher: AcceptingPublisher{}, Broker: events.NewBroker(),
			Listen:     database.Pool.Listener,
			Events:     wake,
			RoleClaims: UnclaimedRoles{}, Sessions: UnclaimedRoles{},
		}).Run(ctx)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the outbox to stop", stopped)
	}()
	return PublishedEventDeliveries(t, database, eventType, id)
}

// PublishedEventDeliveries waits for an outbox already running on database to publish every
// eventType event about id, and reads each one's notify and destinations, in order.
func PublishedEventDeliveries(t *testing.T, database *store.Store, eventType, id string) []EventDelivery {
	t.Helper()
	const about = `from event_delivery where type = $1 and payload->>'id' = $2`
	testwait.Until(t, fmt.Sprintf("the outbox to publish every %s event for %s (the count unpublished of the count in all)", eventType, id), func() (string, bool) {
		var unpublished, total int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) filter (where published_at is null), count(*) `+about,
			eventType, id).Scan(&unpublished, &total); err != nil {
			t.Fatalf("count %s events for %s: %v", eventType, id, err)
		}
		return fmt.Sprintf("%d of %d unpublished", unpublished, total), total > 0 && unpublished == 0
	})
	rows, err := database.Pool.Query(context.Background(), `select notify, published_destinations `+about+` order by id`, eventType, id)
	if err != nil {
		t.Fatalf("read %s deliveries for %s: %v", eventType, id, err)
	}
	deliveries, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (EventDelivery, error) {
		var delivery EventDelivery
		return delivery, row.Scan(&delivery.Notify, &delivery.Destinations)
	})
	if err != nil {
		t.Fatalf("decode %s deliveries for %s: %v", eventType, id, err)
	}
	return deliveries
}

type AcceptingPublisher struct{ envoybustest.NoBatches }

func (AcceptingPublisher) Connected() bool { return true }

func (AcceptingPublisher) ConnectionChanged() <-chan struct{} { return nil }

func (p AcceptingPublisher) WindowUntil(func() time.Time) envoybustest.Sender { return p }

func (AcceptingPublisher) PublishAsync(contracts.Envelope) <-chan error {
	accepted := make(chan error, 1)
	accepted <- nil
	return accepted
}

func (AcceptingPublisher) Request(string, contracts.Envelope, envoybustest.RequestOptions) <-chan error {
	accepted := make(chan error, 1)
	accepted <- nil
	return accepted
}

func (AcceptingPublisher) PublishStoredAsync(string, contracts.Envelope, string, *envoybustest.KeptCopyIdentity) <-chan error {
	accepted := make(chan error, 1)
	accepted <- nil
	return accepted
}

func (AcceptingPublisher) AcknowledgedAt(<-chan error) time.Time { return time.Time{} }

func (AcceptingPublisher) Probe(time.Duration) error { return nil }
