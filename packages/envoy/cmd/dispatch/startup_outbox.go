package main

import (
	"context"
	"errors"
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/roles"
)

func (startup *startupState) startOutbox() {
	ctx, natsClient, database := startup.ctx, startup.natsClient, startup.database
	broker, met := startup.broker, startup.met
	var outboxPublisher *outbox.Outbox
	var outboxStopped chan struct{}
	postSystemMessage := &startup.postSystemMessage
	outboxPublishFailures := met.NewCounter(
		"envoy_dispatch_outbox_publish_failures_total",
		"Destinations of an outbox publish attempt that were not reached, by reason: denied (the server refused the send under the connection's own publish permissions), refused (NATS refuses it however often it is retried), unanswered (NATS took the forward and the stream did not acknowledge the copy it stored, which is the whole of a forward's answer) or failed (every other failure)",
	)
	outboxRoleForwardsHeld := met.NewCounter(
		"envoy_dispatch_outbox_role_forwards_held_total",
		"Role forwards an event's holder resolution held pending with nothing sent, by the holder's state: unresponsive (the holder is past the live window), undated (nothing dates the holder) or unresolved (the role claim or the holder's session could not be read)",
	)
	if natsClient != nil {
		outboxPool, err := database.Pool.Outbox()
		if err != nil {
			slog.Error("dispatch: open the events outbox's pool", "error", err)
			startup.exitBoot()
		}
		deps := startup.roleHolderDeps(&store.Store{Pool: outboxPool})
		deps.Publisher = natsClient
		deps.Broker = broker
		deps.Listen = database.Pool.Listener
		deps.KeptLanes = natsClient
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
		outboxStopped = make(chan struct{})
		go func() {
			defer close(outboxStopped)
			outboxPublisher.Run(ctx)
		}()
	}
	startup.outboxPublisher = outboxPublisher
	startup.outboxStopped = outboxStopped
}

func (startup *startupState) roleHolderDeps(database *store.Store) outbox.Deps {
	deps := outbox.Deps{Store: database}
	if startup.natsClient != nil {
		holders := roles.NewBuckets(startup.natsClient, startup.boot.RoleHolderWindows)
		deps.RoleClaims, deps.Sessions = holders, holders
	}
	return deps
}
