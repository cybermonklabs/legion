//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
//envoyboundary:allow import github.com/sjawhar/envoy/internal/roles dispatch://INFRA-7347
package main

import (
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/roles"
)

var outboxSendBuckets = func() []float64 {
	var bounds []float64
	for bound := 0.001; bound < 0.05; bound *= 1.25 {
		bounds = append(bounds, bound)
	}
	return append(bounds, 0.05, 0.075, 0.1, 0.25, 0.5, 1, 2.5, 5)
}()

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
	ctx, outboxClient, database := startup.ctx, startup.outboxClient, startup.database
	broker, met := startup.broker, startup.met
	outboxPublishFailures := met.NewCounter(
		"envoy_dispatch_outbox_publish_failures_total",
		"Destinations of an outbox publish attempt that were not reached, by reason: denied (the server refused the send under the connection's own publish permissions), refused (NATS refuses it however often it is retried), unanswered (NATS took the forward and the stream did not acknowledge the copy it stored, which is the whole of a forward's answer) or failed (every other failure)",
	)
	outboxRoleForwardsHeld := met.NewCounter(
		"envoy_dispatch_outbox_role_forwards_held_total",
		"Role forwards an event's holder resolution held pending with nothing sent, by the holder's state: unresponsive (the holder is past the live window), undated (nothing dates the holder) or unresolved (the role claim or the holder's session could not be read)",
	)
	outboxWindows := met.NewCounter(
		"envoy_dispatch_outbox_windows_total",
		"Runs of one lane's topic publishes the outbox handed to a JetStream fast batch, by outcome: batch (the batch covered the run whole), stopped (the batch stopped or went unanswered part-way, some of it sent) or one_at_a_time (none of it sent: the stream or its server takes no fast batch, or a refusal came before the first send)",
	)
	var holderClient *bus.Client
	if outboxClient != nil {
		holderClient = outboxClient.Client
	}
	deps := startup.roleHolderDepsOn(&store.Store{Pool: outboxPool}, holderClient)
	deps.Broker, deps.Listen = broker, database.Pool.Listener
	deps.Intents, deps.IntentStore = startup.background.RelayIntent, database
	deps.LaneWindow = startup.boot.OutboxLaneWindow
	if outboxClient != nil {
		deps.UnsentReads = database.Pool
		deps.Publisher = outboxClient
		deps.KeptLanes = outboxClient
		deps.PostIssueMessage = startup.background.PostSystemMessage
		deps.PublishFailures = outboxPublishFailures
		deps.RoleForwardsHeld = outboxRoleForwardsHeld
		deps.Metrics = met
		deps.Windows = outboxWindows
		sends := met.NewHistogram("envoy_dispatch_outbox_send_seconds",
			"Seconds from each acknowledged send's hand-off to NATS to its answer, a fast batch's first message and its commit each one send", outboxSendBuckets)
		outboxClient.ObserveAcknowledgedSends(func(d time.Duration) { sends.Observe(d.Seconds()) })
	}
	running := outbox.New(deps)
	if outboxClient != nil {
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
	return startup.roleHolderDepsOn(database, startup.natsClient)
}

func (startup *startupState) roleHolderDepsOn(database *store.Store, client *bus.Client) outbox.Deps {
	deps := outbox.Deps{Store: database}
	if client != nil {
		holders := roles.NewBuckets(client, startup.boot.RoleHolderWindows)
		deps.RoleClaims, deps.Sessions = holders, holders
	}
	return deps
}
