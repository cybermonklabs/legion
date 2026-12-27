//envoyboundary:allow import github.com/sjawhar/envoy/internal/roles dispatch://INFRA-7347
package main

import (
	"context"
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
	ctx, replyPath, database := startup.ctx, startup.replyPath, startup.database
	broker, met := startup.broker, startup.met
	outboxPublishFailures := met.NewCounter(
		"envoy_dispatch_outbox_publish_failures_total",
		"Destinations of an outbox publish attempt that were not reached, by reason: denied (the server refused the send under the connection's own publish permissions), refused (NATS refuses it however often it is retried), holder (a fallback copy whose role forward its holder's resolution held pending, with nothing sent), unanswered (NATS took the forward and the stream did not acknowledge the copy it stored, which is the whole of a forward's answer) or failed (every other failure)",
	)
	outboxRoleForwardsHeld := met.NewCounter(
		"envoy_dispatch_outbox_role_forwards_held_total",
		"Role forwards of an event or an expired copy that the holder's resolution held pending with nothing sent, by the holder's state: unresponsive (the holder is past the live window), undated (nothing dates the holder) or unresolved (the role claim or the holder's session could not be read)",
	)
	outboxWindows := met.NewCounter(
		"envoy_dispatch_outbox_windows_total",
		"Runs of one lane's topic publishes the outbox handed to a JetStream fast batch, by outcome: batch (the batch covered the run whole), stopped (the batch stopped or went unanswered part-way, some of it sent) or one_at_a_time (none of it sent: the stream or its server takes no fast batch, or a refusal came before the first send)",
	)
	deps := outbox.Deps{Store: &store.Store{Pool: outboxPool}, Broker: broker, Listen: database.Pool.Listener}
	deps.Intents, deps.IntentStore = startup.background.RelayIntent, database
	deps.LaneWindow = startup.boot.OutboxLaneWindow
	if replyPath != nil {
		deps.UnsentReads = database.Pool
		holders := roles.NewBuckets(replyPath, startup.boot.RoleHolderWindows)
		deps.Publisher, deps.KeptLanes = replyPath, replyPath
		deps.RoleClaims, deps.Sessions = holders, holders
		deps.WatchControllerClaims = func(ctx context.Context, wake func(project string)) error {
			return roles.WatchControllerClaims(ctx, startup.natsClient, wake)
		}
		deps.PostIssueMessage = startup.background.PostSystemMessage
		deps.PublishFailures = outboxPublishFailures
		deps.RoleForwardsHeld = outboxRoleForwardsHeld
		deps.Metrics = met
		deps.Windows = outboxWindows
	}
	running := outbox.New(deps)
	if replyPath != nil {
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
