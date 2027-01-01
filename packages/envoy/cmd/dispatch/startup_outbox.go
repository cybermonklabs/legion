package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/roleresolution"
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
	ctx, replyPath, database := startup.ctx, startup.replyPath, startup.database
	broker, met, runner := startup.broker, startup.met, &startup.runner
	logCopiesOwedBeforeIntents(ctx, database)
	outboxPublishFailures := met.NewCounter(
		"envoy_dispatch_outbox_publish_failures_total",
		"Destinations of an outbox publish attempt that were not reached, by reason: denied (the server refused the send under the connection's own publish permissions), refused (NATS refuses it however often it is retried), unanswered (NATS took the forward and the stream did not acknowledge the copy it stored, which is the whole of a forward's answer), role_service (the role service did not take the copy, which waits and is sent again), send_window (a post's send limit passed before its request started) or failed (every other failure)",
	)
	outboxRoleForwardsHeld := met.NewCounter(
		"envoy_dispatch_outbox_role_forwards_held_total",
		"Role forwards of an event or an expired copy that the holder's resolution held pending with nothing sent, by the holder's state: unresponsive (the holder is past the live window), undated (nothing dates the holder) or unresolved (the role claim or the holder's session could not be read)",
	)
	outboxWindows := met.NewCounter(
		"envoy_dispatch_outbox_windows_total",
		"Runs of one owner's publishes to one destination (its topics, a session or a dependent issue) the outbox handed to a JetStream fast batch, by outcome: batch (the batch covered the run whole), stopped (the batch stopped or went unanswered part-way, some of it sent) or one_at_a_time (none of it sent: the stream or its server takes no fast batch, or a refusal came before the first send)",
	)
	outboxSendTimes := outbox.NewSendTimes(met)
	outboxEventsPublished := met.NewCounter(outbox.EventsPublishedMetric,
		"Events the outbox's batch records moved from unpublished to published: each unique Envoy message, whatever number of destinations it was sent to")
	deps := outbox.Deps{Store: &store.Store{Pool: outboxPool}, Instance: database.Pool.Identity(), Broker: broker,
		SessionCopyForm: startup.boot.SessionCopyForm, Events: startup.wakes.outboxEvents}
	deps.Listen = func(ctx context.Context) (*pgx.Conn, error) {
		return database.Pool.Dedicated(ctx, store.OutboxListenerApplicationName)
	}
	deps.RunRankOrders = startup.background.RunRankOrders
	deps.Intents, deps.IntentStore = startup.background.RelayIntent, database
	deps.SendTimes, deps.RoundTrips = outboxSendTimes, startup.outboxRoundTrips
	if replyPath != nil {
		deps.UnsentReads = database.Pool
		holders := roleresolution.NewBuckets(replyPath, startup.boot.RoleHolderWindows)
		deps.Publisher, deps.KeptLanes, deps.LaneWindow = replyPath, replyPath, startup.outboxLaneWindow
		deps.RoleClaims, deps.Sessions = startup.roleClaims(holders), holders
		deps.WatchControllerClaims = func(ctx context.Context, wake func(project string)) error {
			return roleresolution.WatchControllerClaims(ctx, startup.natsClient, wake)
		}
		deps.Undelivered = startup.background.Undelivered
		deps.TaskPlanDependents = workflowstore.DependentTaskPlanIssueKeysOfSources
		deps.PostIssueMessage = startup.background.PostSystemMessage
		deps.PublishFailures = outboxPublishFailures
		deps.RoleForwardsHeld = outboxRoleForwardsHeld
		deps.Windows = outboxWindows
		deps.EventsPublished = outboxEventsPublished
		deps.Metrics = met
		deps.RoleSender, deps.PrivateCopyRefusal = startup.roleSender, startup.privateCopyRefusal
	}
	running := outbox.New(deps)
	if replyPath != nil {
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
	deps := outbox.Deps{Store: database, RolesAtService: startup.boot.RoleDelivery == roleDeliveryService}
	if startup.natsClient != nil {
		holders := roleresolution.NewBuckets(startup.natsClient, startup.boot.RoleHolderWindows)
		deps.RoleClaims, deps.Sessions = startup.roleClaims(holders), holders
	}
	return deps
}

// roleClaims is where this process reads who holds a role: the role service where a directory of it asks
// there too, so that the two name one holder under one epoch, and else bucket.
func (startup *startupState) roleClaims(bucket roleresolution.ClaimStore) roleresolution.ClaimStore {
	if startup.roleHolders == nil {
		return bucket
	}
	return roleLeases{startup.roleHolders}
}

type roleLeases struct{ holders *dispatchenvoy.RoleReader }

func (l roleLeases) RoleClaim(ctx context.Context, role string) (roleresolution.RoleClaim, error) {
	holder, err := l.holders.Holder(ctx, role)
	if errors.Is(err, dispatchenvoy.ErrNoRoleHolder) {
		return roleresolution.RoleClaim{}, nil
	}
	return roleresolution.RoleClaim{HolderSessionID: holder.SessionID, BoundEpoch: holder.Epoch}, err
}
