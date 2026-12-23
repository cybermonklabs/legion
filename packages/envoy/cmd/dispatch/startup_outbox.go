package main

import (
	"context"
	"errors"
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/roleholder"
)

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
	// The relay runs in both arms; the intent pass and its claim renewal run on the relay's own
	// pool, where the relay writes (store.OnRelayPool): the outbox's own holds two connections,
	// the publisher hold's renewal and the scan's one statement at a time (store outboxPoolSize).
	deps := startup.roleHolderDeps(&store.Store{Pool: outboxPool})
	deps.Broker, deps.Listen = broker, database.Pool.Listener
	deps.Intents, deps.IntentStore = startup.background.RelayIntent, database
	if natsClient != nil {
		deps.Publisher = natsClient
		deps.KeptLanes = natsClient
		deps.PostIssueMessage = startup.background.PostSystemMessage
		deps.FollowerTopicVisible = startup.background.FollowerTopicVisible
		deps.PublicAskSessions = startup.background.PublicAskSessions
		deps.PublishFailures = outboxPublishFailures
		deps.RoleForwardsHeld = outboxRoleForwardsHeld
		deps.Metrics = met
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
// The resolver is built before the API, so it must read the registered judge when called.
func (startup *startupState) roleHolderDeps(database *store.Store) outbox.Deps {
	deps := outbox.Deps{Store: database}
	deps.ReadControllerRoles = func(ctx context.Context) (map[string][]string, error) {
		return legion.ReadControllerRoles(ctx, database.Pool)
	}
	if startup.natsClient != nil {
		holders := roles.NewBuckets(startup.natsClient, startup.boot.RoleHolderWindows)
		deps.RoleClaims, deps.Sessions = holders, holders
		deps.ReadControllerHolder = func(ctx context.Context, role string) (string, error) {
			holder, err := roles.ResolveHolder(ctx, holders, holders, role)
			if err != nil || !roleholder.HoldsControllerRole(string(holder.HolderState), holder.HolderHandedBack) {
				return "", err
			}
			return holder.Holder, nil
		}
	}
	deps.WriterJudge = func(ctx context.Context, writer model.Actor, issueKey, artifactID *string) func(model.Route) (bool, error) {
		judge := startup.writerJudge.Load()
		if judge == nil {
			return func(model.Route) (bool, error) {
				return false, errors.New("the API server is not registered yet")
			}
		}
		return (*judge)(ctx, writer, issueKey, artifactID)
	}
	return deps
}
