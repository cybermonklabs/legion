package main

import (
	"context"
	"errors"
	"log/slog"
	"os"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/roles"
)

func (startup *startupState) startOutbox() {
	ctx, natsClient, database := startup.ctx, startup.natsClient, startup.database
	broker, met := startup.broker, startup.met
	// The outbox runs with NATS (the publisher and the delivery intent relay) and without it (the
	// relay alone, under the same dispatch-outbox hold, publishing no event): every write that
	// makes a delivery commits its intent and sends nothing (dispatch://INFRA-7343), so a process
	// with no outbox would deliver no mention and no message. outboxPublisher stays nil without
	// NATS, so /healthz reports outbox_publisher false. outboxStopped is closed once its Run has
	// returned - its last batch recorded and its hold released - which shutdown waits for before
	// it closes the pool.
	var outboxPublisher *outbox.Outbox
	var outboxStopped chan struct{}
	// The API server's writer of an issue message (outbox.Deps.PostIssueMessage) and its delivery
	// intent relay (outbox.Deps.Intents). The outbox starts before the API server is registered
	// (routes.New, in prepareServer), so both read from atomic pointers once that has happened,
	// and a post or a relay before it fails and is tried again on its own back-off.
	postSystemMessage := &startup.postSystemMessage
	relayIntent := &startup.relayIntent
	intentRelay := outbox.IntentRelayFunc(func(
		ctx context.Context, intent model.DeliveryIntent, fence func(context.Context, pgx.Tx) error,
	) (model.IntentOutcome, error) {
		relay := relayIntent.Load()
		if relay == nil {
			return model.IntentOutcome{}, errors.New("the API server is not registered yet")
		}
		return (*relay)(ctx, intent, fence)
	})
	outboxPublishFailures := met.NewCounter(
		"envoy_dispatch_outbox_publish_failures_total",
		"Destinations of an outbox publish attempt that were not reached, by reason: denied (the server refused the send under the connection's own publish permissions), refused (NATS refuses it however often it is retried), unanswered (NATS took the forward and the stream did not acknowledge the copy it stored, which is the whole of a forward's answer) or failed (every other failure)",
	)
	// The holds beside the failures: a role-routed event whose holder is not answering is waiting
	// for that session, with nothing sent and nothing failed, so it is counted here rather than
	// under the publish failures an operator alerts on (outbox.Deps.RoleForwardsHeld).
	outboxRoleForwardsHeld := met.NewCounter(
		"envoy_dispatch_outbox_role_forwards_held_total",
		"Role forwards an event's holder resolution held pending with nothing sent, by the holder's state: unresponsive (the holder is past the live window), undated (nothing dates the holder) or unresolved (the role claim or the holder's session could not be read)",
	)
	// The delivery relay's own pool, opened with every one of its connections at once and before
	// the outbox that drives the relay: on the shared pool the relay's statements queue behind
	// the requests, and a burst of messages to one session is relayed only once the connections
	// those requests are growing the pool by have been built (store relayPoolSize).
	if err := database.Pool.OpenRelay(); err != nil {
		slog.Error("dispatch: open the delivery relay's pool", "error", err)
		os.Exit(1)
	}
	outboxPool, err := database.Pool.Outbox()
	if err != nil {
		slog.Error("dispatch: open the events outbox's pool", "error", err)
		os.Exit(1)
	}
	var running *outbox.Outbox
	if natsClient != nil {
		deps := startup.roleHolderDeps(&store.Store{Pool: outboxPool})
		deps.Publisher = natsClient
		deps.Broker = broker
		deps.Listen = database.Pool.Listener
		deps.KeptLanes = natsClient
		deps.Intents = intentRelay
		// The intent pass and its claim renewal run on the relay's own pool, where the relay
		// writes (store.OnRelayPool): the outbox's own holds two connections, the publisher
		// hold's renewal and the scan's one statement at a time (store outboxPoolSize).
		deps.IntentStore = database
		deps.PostIssueMessage = func(ctx context.Context, actor model.Actor, message model.SystemMessage) (string, error) {
			post := postSystemMessage.Load()
			if post == nil {
				return "", errors.New("the API server is not registered yet")
			}
			return (*post)(ctx, actor, message)
		}
		deps.PublishFailures = outboxPublishFailures
		deps.RoleForwardsHeld = outboxRoleForwardsHeld
		deps.Metrics = met
		outboxPublisher = outbox.New(deps)
		running = outboxPublisher
	} else {
		running = outbox.New(outbox.Deps{
			Store:       &store.Store{Pool: outboxPool},
			Broker:      broker,
			Listen:      database.Pool.Listener,
			Intents:     intentRelay,
			IntentStore: database,
		})
	}
	outboxStopped = make(chan struct{})
	go func() {
		defer close(outboxStopped)
		running.Run(ctx)
	}()
	startup.outboxPublisher = outboxPublisher
	startup.outboxStopped = outboxStopped
}

// roleHolderDeps uses the supplied store and, with NATS, the listeners' holder windows.
// The publisher and write-recipient resolver use separate database pools.
func (startup *startupState) roleHolderDeps(database *store.Store) outbox.Deps {
	deps := outbox.Deps{Store: database}
	if startup.natsClient != nil {
		holders := roles.NewBuckets(startup.natsClient, startup.boot.RoleHolderWindows)
		deps.RoleClaims, deps.Sessions = holders, holders
	}
	return deps
}
