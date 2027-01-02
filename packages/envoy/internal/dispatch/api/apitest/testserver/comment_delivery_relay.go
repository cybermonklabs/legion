//go:build testhooks

package testserver

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func RunOutboxBeside(t *testing.T, deps core.Deps, publisher outbox.Publisher) {
	t.Helper()
	runOutboxBeside(t, deps, publisher, false)
}

// RunAdmittedOutboxBeside is RunOutboxBeside with DISPATCH_CONTROLLER_DELIVERY_GATE on, as
// production's outbox runs: each automatic copy is stored through a ControllerDeliveryAdmission
// of deps.Store before publisher takes it.
func RunAdmittedOutboxBeside(t *testing.T, deps core.Deps, publisher outbox.Publisher) {
	t.Helper()
	runOutboxBeside(t, deps, AdmittedOutboxPublisher{Publisher: publisher, Admission: ControllerDeliveryAdmission(t, deps.Store)}, true)
}

func runOutboxBeside(t *testing.T, deps core.Deps, publisher outbox.Publisher, gate bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: deps.Store, Publisher: publisher, Broker: deps.Events,
			Listen: deps.Store.Pool.Listener, Intents: RelayOf(deps), Logger: deps.Logger,
			ControllerDeliveryGate: gate,
		}).Run(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		testwait.Receive(t, "the outbox beside the test to return once cancelled", stopped)
	})
}

// AdmittedEventDeliveries is apitest.EventDeliveries with DISPATCH_CONTROLLER_DELIVERY_GATE on, as
// production's outbox runs: the outbox it runs stores each automatic copy through a
// ControllerDeliveryAdmission of database.
func AdmittedEventDeliveries(t *testing.T, database *store.Store, eventType, id string) []apitest.EventDelivery {
	t.Helper()
	publisher := AdmittedOutboxPublisher{Publisher: apitest.AcceptingPublisher{}, Admission: ControllerDeliveryAdmission(t, database)}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: database, Publisher: publisher, Broker: events.NewBroker(), Listen: database.Pool.Listener,
			RoleClaims: apitest.UnclaimedRoles{}, Sessions: apitest.UnclaimedRoles{},
			ControllerDeliveryGate: true,
		}).Run(ctx)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the outbox to stop", stopped)
	}()
	return apitest.PublishedEventDeliveries(t, database, eventType, id)
}
