package main

import (
	"context"
	"errors"
	"log/slog"
	"os"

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
	// events a role did not take with (outbox.Deps.PostIssueMessage), and its judgment of a
	// writer's reach (roleHolderDeps). The outbox starts after the API server is registered
	// (routes.New, in prepareServer; runDispatch), so both are stored by then.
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
// The publisher and write-recipient resolver use separate database pools. Both judge an event's
// copies through a stored route by the API server's own rule (outbox.Deps.WriterReaches,
// api.Background.WriterReaches), which they read from here: the write-recipient resolver is built
// with the app context, before the API server that runs on it is registered (routes.New, in
// prepareServer), and a judgment before registration fails, which backs the event off as any
// failed read does. The outbox starts after registration (runDispatch), so none of its judgments
// meets that failure.
func (startup *startupState) roleHolderDeps(database *store.Store) outbox.Deps {
	deps := outbox.Deps{Store: database}
	if startup.natsClient != nil {
		holders := roles.NewBuckets(startup.natsClient, startup.boot.RoleHolderWindows)
		deps.RoleClaims, deps.Sessions = holders, holders
	}
	writerReaches := &startup.writerReaches
	deps.WriterReaches = func(ctx context.Context, writer model.Actor, issueKey, artifactID *string, route model.Route) (bool, error) {
		reaches := writerReaches.Load()
		if reaches == nil {
			return false, errors.New("the API server is not registered yet")
		}
		return (*reaches)(ctx, writer, issueKey, artifactID, route)
	}
	return deps
}
