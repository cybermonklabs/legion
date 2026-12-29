//envoyboundary:allow import github.com/sjawhar/envoy/internal/roles dispatch://INFRA-7486
package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/roles"
)

const owedCopiesTimeout = 5 * time.Second

func (startup *startupState) openOutboxPools() *store.Pool {
	if !startup.runner.allows(jobOutboxPublisher) {
		return nil
	}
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
	if outboxPool == nil {
		return
	}
	ctx, natsClient, database := startup.ctx, startup.natsClient, startup.database
	broker, met, runner := startup.broker, startup.met, &startup.runner
	logCopiesOwedBeforeIntents(ctx, database)
	outboxPublishFailures := met.NewCounter(
		"envoy_dispatch_outbox_publish_failures_total",
		"Destinations of an outbox publish attempt that were not reached, by reason: denied (the server refused the send under the connection's own publish permissions), refused (NATS refuses it however often it is retried), unanswered (NATS took the forward and the stream did not acknowledge the copy it stored, which is the whole of a forward's answer) or failed (every other failure)",
	)
	outboxRoleForwardsHeld := met.NewCounter(
		"envoy_dispatch_outbox_role_forwards_held_total",
		"Role forwards of an event or an expired copy that the holder's resolution held pending with nothing sent, by the holder's state: unresponsive (the holder is past the live window), undated (nothing dates the holder) or unresolved (the role claim or the holder's session could not be read)",
	)
	outboxSendTimes := outbox.NewSendTimes(met)
	outboxEventsPublished := met.NewCounter(outbox.EventsPublishedMetric,
		"Events the outbox's batch records moved from unpublished to published: each unique Envoy message, whatever number of destinations it was sent to")
	deps := withOutboxHold(startup.roleHolderDeps(&store.Store{Pool: outboxPool}), startup.boot)
	deps.Broker = broker
	deps.Listen = func(ctx context.Context) (*pgx.Conn, error) {
		return database.Pool.Dedicated(ctx, store.OutboxListenerApplicationName)
	}
	deps.RunRankOrders = startup.background.RunRankOrders
	deps.Intents, deps.IntentStore = startup.background.RelayIntent, database
	deps.SendTimes = outboxSendTimes
	if natsClient != nil {
		deps.UnsentReads = database.Pool
		deps.Publisher = natsClient
		deps.KeptLanes = natsClient
		deps.QueueUndelivered = startup.background.QueueUndelivered
		deps.TaskPlanDependents = workflowstore.DependentTaskPlanIssueKeys
		deps.PostIssueMessage = startup.background.PostSystemMessage
		deps.PublishFailures = outboxPublishFailures
		deps.RoleForwardsHeld = outboxRoleForwardsHeld
		deps.EventsPublished = outboxEventsPublished
		deps.Metrics = met
	}
	running := outbox.New(deps)
	if natsClient != nil {
		startup.outboxPublisher = running
	}
	serving := startup.serving
	startup.outboxStopped = runner.startTrackedJob(jobOutboxPublisher, func() {
		select {
		case <-ctx.Done():
			return
		case <-serving:
		}
		running.Run(ctx)
	})
}

func logCopiesOwedBeforeIntents(ctx context.Context, database *store.Store) {
	ctx, cancel := context.WithTimeout(ctx, owedCopiesTimeout)
	defer cancel()
	owed, err := graphcensus.CopiesOwedBeforeIntents(ctx, database)
	if err != nil {
		slog.Warn("dispatch: read what a build before the delivery intents still owes", "error", err)
		return
	}
	if owed != (graphcensus.CopiesOwed{}) {
		slog.Error("dispatch: a build before the delivery intents still owes copies of comments: its fallback copies are never sent, and its comment events go out as ordinary copies, so a session that already has the mention can see the comment twice",
			"fallback_copies", owed.FallbackCopies, "comment_events", owed.CommentEvents)
	}
}

func (startup *startupState) roleHolderDeps(database *store.Store) outbox.Deps {
	deps := outbox.Deps{Store: database}
	if startup.natsClient != nil {
		holders := roles.NewBuckets(startup.natsClient, startup.boot.RoleHolderWindows)
		deps.RoleClaims, deps.Sessions = holders, holders
	}
	return deps
}

// withOutboxHold gives deps the publisher hold that boot names: a deployment leaves
// DISPATCH_TEST_OUTBOX_HOLD_TTL unset, so its outbox holds for outbox.PublisherHoldTTL, and only a
// test process shortens it.
func withOutboxHold(deps outbox.Deps, boot bootConfig) outbox.Deps {
	deps.HoldTTL = boot.OutboxHoldTTL
	return deps
}
