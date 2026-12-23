package main

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/roles"
)

// Open the pools before starting the intakes, so a pool failure takes no intake hold. A process
// whose roles do not run the outbox (jobOutboxPublisher, a worker job) opens neither, and answers
// nil.
func (startup *startupState) openOutboxPools() *store.Pool {
	if !startup.runner.allows(jobOutboxPublisher) {
		return nil
	}
	database := startup.database
	// The delivery relay's own pool, opened with every one of its connections at once and before
	// the outbox that drives the relay: on the shared pool the relay's statements queue behind
	// the requests, and a burst of messages to one session is relayed only once the connections
	// those requests are growing the pool by have been built (store relayPoolSize).
	if err := database.Pool.OpenRelay(); err != nil {
		slog.Error("dispatch: open the delivery relay's pool", "error", err)
		startup.exitBoot()
	}
	outboxPool, err := database.Pool.Outbox()
	if err != nil {
		slog.Error("dispatch: open the events outbox's pool", "error", err)
		startup.exitBoot()
	}
	return outboxPool
}

// startOutbox runs the outbox on the pool openOutboxPools opened, and nothing where it opened
// none. The relay runs with or without NATS: a write commits its delivery intent but does not
// send it. With no NATS, the outbox only relays intents and /healthz reports outbox_publisher
// false.
func (startup *startupState) startOutbox(outboxPool *store.Pool) {
	if outboxPool == nil {
		return
	}
	ctx, natsClient, database := startup.ctx, startup.natsClient, startup.database
	broker, met, runner := startup.broker, startup.met, &startup.runner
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
	// The relay runs in both arms; the intent pass and its claim renewal run on the relay's own
	// pool, where the relay writes (store.OnRelayPool): the outbox's own holds two connections,
	// the publisher hold's renewal and the scan's one statement at a time (store outboxPoolSize).
	deps := startup.roleHolderDeps(&store.Store{Pool: outboxPool})
	deps.Broker = broker
	deps.Listen = func(ctx context.Context) (*pgx.Conn, error) {
		return database.Pool.Dedicated(ctx, store.OutboxListenerApplicationName)
	}
	deps.Intents, deps.IntentStore = startup.background.RelayIntent, database
	if natsClient != nil {
		deps.Publisher = natsClient
		deps.KeptLanes = natsClient
		deps.PostIssueMessage = startup.background.PostSystemMessage
		deps.PublishFailures = outboxPublishFailures
		deps.RoleForwardsHeld = outboxRoleForwardsHeld
		deps.Metrics = met
	}
	running := outbox.New(deps)
	if natsClient != nil {
		startup.outboxPublisher = running
	}
	serving := startup.serving
	// Held duty. Wait for admission before taking the publisher hold or trying a send. Run scans
	// pending work on its first pass, so no event committed while waiting needs another wake.
	startup.outboxStopped = runner.startTrackedJob(jobOutboxPublisher, func() {
		select {
		case <-ctx.Done():
			return
		case <-serving:
		}
		running.Run(ctx)
	})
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
