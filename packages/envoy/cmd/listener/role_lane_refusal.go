package main

import (
	"context"
	"log/slog"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/roleholder"
)

// refusalExceptionBound is the most of a refused publish's machine payload its exception carries.
// The exception embeds the original payload, so without a bound a large refused publish would make
// an envelope past the server's max payload, which NATS refuses whole (bus.ErrTooLarge) on every
// attempt: the refusal would log exceptionPublishFailedLine, which the deployed publish-failure
// alarm matches, for a message nothing was wrong with. A payload past this is left out and the
// exception still carries the topic, the reason, the dedupe key and the one-line payload_summary,
// which is what a consumer of the refusal needs. 64 KiB keeps the exception far below NATS's
// default 1 MiB max payload, and every notice the Legion daemon publishes to a role is orders of
// magnitude smaller, so its own reports always carry their payload whole.
const refusalExceptionBound = 64 << 10

// publishRefusalException raises the role-lane exception of a publish this listener refused 404
// because no live session holds the role (roleSend.noHolder, after the keep lane kept nothing). It
// adds that bus signal; no Legion consumer acts on a peer's refusal today. The daemon's consumer
// handles only its own notices, and it treats these two reasons as a refused outbox row that
// retries on its own. A consumer that should act for a peer would have to wake or re-claim the
// claim behind the refused topic. The envelope is the delivery path's own
// (deliveryExceptionEnvelope), and the reason is the shared no-holder reason (roleholder). A state
// this function receives that roleholder does not list raises no exception, so a new listener
// state cannot become a reason the daemon calls malformed.
//
// It publishes on a goroutine of its own, after the caller has written the 404. net/http holds a
// handler's answer until the handler returns, so publishing in line would delay the 404 by as long
// as the publish takes -- up to the bus's own publish bound on a reconnecting connection, past this
// route's own budget and past the Envoy client's per-attempt deadline, whose retry would refuse a
// second time and raise a second exception. The publish keeps that bus bound itself (publishOn),
// so this detached call adds no second one. Nothing waits for it, nothing retries it, and a failure
// is logged (exceptionPublishFailedLine) and nothing more.
//
// The exception is published on its exception subject in the form view answers the role's project
// in at this write (exceptionProject, answerOf): a role of a closing or private project's refusal
// is reported on private.<P>.notifications.envoy.exceptions.notifications.role.<role>, over core
// NATS as its public lane is (bus.RoleLane), and its envelope's topic stays the public lane. While
// the view cannot tell that project nothing is published, since the daemon's consumer reads the
// public lane alone (publishDeliveryException): the report is held and raised once the view
// answers (privateProjects.whenAnswered), in the form of that answer.
//
// edge is the edge listener's grant, nil on every other listener: an edge listener publishes the
// exception only where its grant holds the lane, a role subject of one of its projects, and
// withholds and counts one of any other role topic (edgeGrant.publishesException, withhold).
func publishRefusalException(client *bus.Client, logger *logging.Logger, edge *edgeGrant, view *privateProjects, item contracts.Envelope, result roles.Resolution) {
	reason := string(result.State)
	if !roleholder.IsNoHolderReason(reason) {
		return
	}
	if !edge.publishesException(item) {
		edge.withhold(logger, item, reason)
		return
	}
	answer := answerOf(view, exceptionProject(item, ""))
	if answer.unknown() {
		view.whenAnswered(answer.project, "exception."+item.EventID+"."+result.Holder+"."+reason, func() {
			publishRefusalException(client, logger, edge, view, item, result)
		})
		return
	}
	exception, err := deliveryExceptionEnvelope(item, reason, result.Holder, refusalExceptionBound)
	if err != nil {
		logger.Error(exceptionPublishFailedLine, slog.String("error", err.Error()), slog.String("topic", item.Topic))
		return
	}
	subject := bus.ExceptionSubject(answer.form(item.Topic))
	go func() {
		if _, err := publishOn(context.Background(), client, subject, exception); err != nil {
			logger.Error(exceptionPublishFailedLine, slog.String("error", err.Error()), slog.String("topic", item.Topic))
		}
	}()
}
