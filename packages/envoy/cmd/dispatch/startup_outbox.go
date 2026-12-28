//envoyboundary:allow import github.com/sjawhar/envoy/internal/roles dispatch://INFRA-7347
package main

import (
	"context"
	"errors"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/roles"
)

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
	outboxPublishFailures := met.NewCounter(
		"envoy_dispatch_outbox_publish_failures_total",
		"Destinations of an outbox publish attempt that were not reached, by reason: denied (the server refused the send under the connection's own publish permissions), refused (NATS refuses it however often it is retried), holder (a fallback copy whose role forward its holder's resolution held pending, with nothing sent), unanswered (NATS took the forward and the stream did not acknowledge the copy it stored, which is the whole of a forward's answer) or failed (every other failure)",
	)
	outboxRoleForwardsHeld := met.NewCounter(
		"envoy_dispatch_outbox_role_forwards_held_total",
		"Role forwards of an event or an expired copy that the holder's resolution held pending with nothing sent, by the holder's state: unresponsive (the holder is past the live window), undated (nothing dates the holder), unresolved (the role claim or the holder's session could not be read), unclaimed-controller (no live session holds the project's controller role) or ineligible-controller (the controller role's live holder may not read the project)",
	)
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
	startup.outboxStopped = runner.startTrackedJob(jobOutboxPublisher, func() {
		select {
		case <-ctx.Done():
			return
		case <-serving:
		}
		running.Run(ctx)
	})
}

// recipientAccessRequired is access.RecipientAccessRequired without its read while this process's own check stands that
// nothing is restricted.
func (startup *startupState) recipientAccessRequired(ctx context.Context, q store.Queryer) (bool, error) {
	if startup.privacyAnswer != nil && startup.privacyAnswer.HeldOpen() {
		return false, nil
	}
	return access.RecipientAccessRequired(ctx, q)
}

func (startup *startupState) roleHolderDeps(database *store.Store) outbox.Deps {
	deps := outbox.Deps{
		Store:                   database,
		RecipientAccessRequired: startup.recipientAccessRequired,
		RecipientMayReadStored:  access.RecipientMayReadStored,
	}
	deps.RecipientCredential = func(ctx context.Context, sessionID string) (model.Actor, error) {
		unknown := model.Actor{Kind: "session", ID: sessionID}
		if startup.appCtx == nil || startup.appCtx.APIDeps().Envoy == nil {
			return unknown, errors.New("the receiving-registration client is unavailable")
		}
		registration, err := startup.appCtx.APIDeps().Envoy.SessionAccess(ctx, sessionID)
		if errors.Is(err, dispatchenvoy.ErrNotFound) {
			return unknown, nil
		}
		if err != nil {
			return unknown, err
		}
		credential := registration.Credential
		if credential == nil {
			return unknown, nil
		}
		return access.RecipientActor(sessionID, credential.Person, credential.Projects, credential.Broker, credential.HeldTo), nil
	}
	if startup.natsClient != nil {
		holders := roles.NewBuckets(startup.natsClient, startup.boot.RoleHolderWindows)
		deps.RoleClaims, deps.Sessions = holders, holders
	}
	return deps
}
