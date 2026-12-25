//envoyboundary:allow import github.com/sjawhar/envoy/internal/roles dispatch://INFRA-7347
package main

import (
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/roles"
)

func (startup *startupState) openOutboxPools() *store.Pool {
	database := startup.database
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

func (startup *startupState) startOutbox(outboxPool *store.Pool) {
	ctx, natsClient, database := startup.ctx, startup.natsClient, startup.database
	broker, met := startup.broker, startup.met
	outboxPublishFailures := met.NewCounter(
		"envoy_dispatch_outbox_publish_failures_total",
		"Destinations of an outbox publish attempt that were not reached, by reason: denied (the server refused the send under the connection's own publish permissions), refused (NATS refuses it however often it is retried), unanswered (NATS took the forward and the stream did not acknowledge the copy it stored, which is the whole of a forward's answer) or failed (every other failure)",
	)
	outboxRoleForwardsHeld := met.NewCounter(
		"envoy_dispatch_outbox_role_forwards_held_total",
		"Role forwards an event's holder resolution held pending with nothing sent, by the holder's state: unresponsive (the holder is past the live window), undated (nothing dates the holder) or unresolved (the role claim or the holder's session could not be read)",
	)
	outboxKeptNoticesUnread := met.NewCounter(
		"envoy_dispatch_outbox_kept_notices_unread_total",
		"Stretches of the notification stream a read of the listeners' kept notices passed unread because they lie below the read floor (the stream's newest 4 h and 300 MB), by reader: expiry (notifications.envoy.kept.expired.>) or given_up (notifications.envoy.kept.given-up.>). Each stretch is noted for the holder of each role whose notices it may hold",
	)
	deps := startup.roleHolderDeps(&store.Store{Pool: outboxPool})
	deps.Broker, deps.Listen = broker, database.Pool.Listener
	deps.Intents, deps.IntentStore = startup.background.RelayIntent, database
	if natsClient != nil {
		deps.Publisher = natsClient
		deps.KeptLanes = natsClient
		deps.PostSystemMessage = startup.background.PostSystemMessage
		deps.PublishFailures = outboxPublishFailures
		deps.RoleForwardsHeld = outboxRoleForwardsHeld
		deps.KeptNoticesUnread = outboxKeptNoticesUnread
		deps.Metrics = met
	}
	running := outbox.New(deps)
	if natsClient != nil {
		startup.outboxPublisher = running
	}
	stopped := make(chan struct{})
	startup.outboxStopped = stopped
	serving := startup.serving
	go func() {
		defer close(stopped)
		select {
		case <-ctx.Done():
			return
		case <-serving:
		}
		running.Run(ctx)
	}()
}

func (startup *startupState) roleHolderDeps(database *store.Store) outbox.Deps {
	deps := outbox.Deps{Store: database}
	if startup.natsClient != nil {
		holders := roles.NewBuckets(startup.natsClient, startup.boot.RoleHolderWindows)
		deps.RoleClaims, deps.Sessions = holders, holders
	}
	return deps
}
