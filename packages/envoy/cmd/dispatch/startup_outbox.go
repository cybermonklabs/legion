package main

import (
	"context"
	"errors"
	"log/slog"
	"os"

	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/roles"
)

func (startup *startupState) startOutbox() {
	ctx, natsClient, database := startup.ctx, startup.natsClient, startup.database
	broker, met := startup.broker, startup.met
	// The outbox runs only with NATS, so a process with NATS disabled never publishes
	// (outboxPublisher stays nil, and /healthz reports outbox_publisher false). outboxStopped is
	// closed once its Run has returned - its last batch recorded and its hold released - which
	// shutdown waits for before it closes the pool; it stays nil with no outbox.
	var outboxPublisher *outbox.Outbox
	var outboxStopped chan struct{}
	// The API server's writer of an issue message, which the outbox posts the message about the
	// events a role did not take with (outbox.Deps.PostIssueMessage). The outbox starts before the
	// API server is registered (routes.New, in prepareServer), so it reads the writer from here
	// once that has happened, and a post before it fails and is tried again on the post's own
	// back-off.
	postSystemMessage := &startup.postSystemMessage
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
	if natsClient != nil {
		outboxPool, err := database.Pool.Outbox()
		if err != nil {
			slog.Error("dispatch: open the events outbox's pool", "error", err)
			os.Exit(1)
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

// roleHolderDeps uses the supplied store and, with NATS, the listeners' holder windows.
// The publisher and write-recipient resolver use separate database pools.
func (startup *startupState) roleHolderDeps(database *store.Store) outbox.Deps {
	deps := outbox.Deps{Store: database}
	if startup.natsClient != nil {
		holders := roles.NewBuckets(startup.natsClient, startup.boot.RoleHolderWindows)
		deps.RoleClaims, deps.Sessions = holders, holders
		deps.Registry = dispatchenvoy.New(startup.boot.EnvoyURL, listenerCredentials(startup.boot)...)
	}
	return deps
}

// listenerCredentials lets the outbox's registry reads present the same identity as the API's
// listener client, including during a release that still serves the shared bearer.
func listenerCredentials(boot bootConfig) []dispatchenvoy.Option {
	options := []dispatchenvoy.Option{dispatchenvoy.WithToken(boot.EnvoyToken)}
	if boot.EnvoyAccountTokenFile != "" {
		options = append(options, dispatchenvoy.WithAccountTokenFile(boot.EnvoyAccountTokenFile))
	}
	if boot.EnvoyGoogleAudience != "" {
		options = append(options, dispatchenvoy.WithGoogleIdentity(boot.EnvoyGoogleAudience))
	}
	return options
}
