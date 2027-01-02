package goingkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// DeliveryRule reports whether event, were its actor to write it now, would reach an agent
// session: a session's own subject or a role's topic among the destinations the outbox selects
// for it, read over routeSet, the route the write sets on its issue ("" clears it), nil for a
// write that sets none. It also answers the owner subjects the outbox sends the event on for
// whoever follows its owner, whom only the listener knows. outbox.WouldDeliver is the rule; this
// package takes it as a dependency because the outbox's tests import this package.
type DeliveryRule func(ctx context.Context, db store.Queryer, notify func(model.Event) bool, event model.Event, routeSet *string) (bool, []string, error)

// StoredDeliveryRule is DeliveryRule over the events stored with ids, read through db, also the
// open transaction that stored them (outbox.WouldDeliverStored).
type StoredDeliveryRule func(ctx context.Context, db store.Queryer, ids []int64) (bool, []string, error)
