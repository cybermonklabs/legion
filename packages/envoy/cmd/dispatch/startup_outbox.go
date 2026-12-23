//envoyboundary:allow import github.com/sjawhar/envoy/internal/roles dispatch://INFRA-7347
package main

import (
	"log/slog"
	"time"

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

// Open the pools before starting the intakes, so a pool failure takes no intake hold.
func (startup *startupState) openOutboxPools() *store.Pool {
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

func (startup *startupState) startOutbox(outboxPool *store.Pool) {
	ctx, natsClient, database := startup.ctx, startup.natsClient, startup.database
	broker, met := startup.broker, startup.met
	// The relay runs with or without NATS: a write commits its delivery intent but does not send
	// it. With no NATS, the outbox only relays intents and /healthz reports outbox_publisher false.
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
	outboxWindows := met.NewCounter(
		"envoy_dispatch_outbox_windows_total",
		"Runs of one lane's topic publishes the outbox handed to a JetStream fast batch, by outcome: batch (the batch covered the run whole), stopped (the batch stopped or went unanswered part-way, some of it sent) or one_at_a_time (none of it sent: the stream or its server takes no fast batch, or a refusal came before the first send)",
	)
	// The relay runs in both arms; the intent pass and its claim renewal run on the relay's own
	// pool, where the relay writes (store.OnRelayPool): the outbox's own holds two connections,
	// the publisher hold's renewal and the scan's one statement at a time (store outboxPoolSize).
	deps := startup.roleHolderDeps(&store.Store{Pool: outboxPool})
	deps.Broker, deps.Listen = broker, database.Pool.Listener
	deps.Intents, deps.IntentStore = startup.background.RelayIntent, database
	deps.LaneWindow = startup.boot.OutboxLaneWindow
	if natsClient != nil {
		deps.Publisher = natsClient
		deps.KeptLanes = natsClient
		deps.PostIssueMessage = startup.background.PostSystemMessage
		deps.PublishFailures = outboxPublishFailures
		deps.RoleForwardsHeld = outboxRoleForwardsHeld
		deps.Metrics = met
		deps.Windows = outboxWindows
		sends := met.NewHistogram("envoy_dispatch_outbox_send_seconds",
			"Seconds from each acknowledged send's hand-off to NATS to its answer, a fast batch's first message and its commit each one send", outboxSendBuckets)
		natsClient.ObserveAcknowledgedSends(func(d time.Duration) { sends.Observe(d.Seconds()) })
	}
	running := outbox.New(deps)
	if natsClient != nil {
		startup.outboxPublisher = running
	}
	stopped := make(chan struct{})
	startup.outboxStopped = stopped
	serving := startup.serving
	// Held duty. Wait for admission before taking the publisher hold or trying a send. Run scans
	// pending work on its first pass, so no event committed while waiting needs another wake.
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
