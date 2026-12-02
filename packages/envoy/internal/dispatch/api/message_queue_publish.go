package api

import (
	"context"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// mayQueueForUnknownSession reports whether an attempt whose last try ended in failure is one
// Dispatch queues itself (queueForUnknownSession): a message to a session, whose attempt names
// that session, whose last try found no live session for it, which this process has a publisher
// for, and which does not ask for a session that is running now.
//
// "no live session" is the one answer that says neither the listener's registry nor its
// known-session store holds the session: the registry read's 404 (resolveDeliveryTarget) and the
// send's own 404 are that fact, so a person sees one outcome for it. A session either store holds
// is the listener's to queue, and it answers the send stopped (deliveryOutcome).
//
// queueForUnknownSession builds the subject from the attempt's session (attemptSessionID), and
// for a record the registry calls gone that is the id the listener answered rather than the one
// the message's target names (resolveDeliveryTarget). So the attempt's session must be the very
// id of the target's parsed session route, and an attempt naming any other session, or none, is
// not queued: a session route's id is never empty (model.ParseRoute), and the subject is always
// that of the session the validated route names, never one an answer put in its place.
//
// A role target keeps its failure: a role whose holder is gone names no session to queue for,
// and a role's message does not belong on the subject of a session that held the role once. A
// send that asks for a running session (connectedOnly, a model or thinking switch) keeps it too,
// since a switch stored for a session that is not running would apply at an unknown later time.
func (s *server) mayQueueForUnknownSession(
	message model.Message, pending pendingMessageDelivery, connectedOnly bool, failure string,
) bool {
	if s.deps.AgentPublisher == nil || connectedOnly || !strings.HasPrefix(failure, noLiveSessionPrefix) {
		return false
	}
	route, err := model.ParseRoute(messageTarget(message.Target))
	return err == nil && route.Kind == "session" && route.ID == pending.resolved.attemptSessionID
}

// queueForUnknownSession queues a targeted message for a session no store of the listener's holds:
// it publishes onto the session's own subject, in the form every reader takes
// (contracts.LegacyAgentSubject, through contracts.AgentSendEnvelope), the envelope the
// listener's send route would have stored for this attempt, under the same dedupe key, and
// answers as a send to a stopped session does - queued, with the envelope it stored, or with
// none and duplicate when the stream already held it.
//
// The listener's delivery of that copy finds no record of the session, waits once for its agent
// wait and then reports the agent wake, which brings a released Legion pod back. The session
// reads the copy from its consumer when it registers again under its id, since that consumer
// starts at the first message stored on the subject that the session has not acknowledged. A
// repeat under the same key - the delivery sweep resuming an attempt whose sender died between
// this publish and its settle, or a Retry in the same mode - is the duplicate the stream reports,
// not a second copy.
//
// A publish that fails queues nothing: the attempt then settles failed with failure and the
// publish's own error, so the person can retry it.
func (s *server) queueForUnknownSession(
	ctx context.Context, message model.Message, pending pendingMessageDelivery, key string,
	wanted contracts.ExpectsReply, failure string,
) sendOutcome {
	envelope := queuedEnvelope(listenerSendInput(
		pending.resolved.attemptSessionID, pending.resolved.Delivery, message.Body, key,
		pending.urgency, wanted, pending.frame, false,
	))
	// The listener refuses to store an envelope that does not validate, and so does this.
	if err := envelope.Validate(); err != nil {
		return sendOutcome{failure: queueFailure(failure, err)}
	}
	duplicate, err := s.deps.AgentPublisher.PublishReportingDuplicateWithin(ctx, envelope)
	if err != nil {
		return sendOutcome{failure: queueFailure(failure, err)}
	}
	// A duplicate names an envelope JetStream discarded, so the attempt records none, as a send's
	// does.
	if duplicate {
		return sendOutcome{duplicate: true, queued: true}
	}
	return sendOutcome{envelopeID: &envelope.EventID, queued: true}
}

// queueFailure is what an attempt records when Dispatch could not queue its message: the
// listener's "no live session <id>" first, then why the publish failed.
func queueFailure(failure string, err error) string {
	return failure + "; Dispatch could not queue it for the session: " + err.Error()
}

// queuedEnvelope is the envelope the listener's send route stores for input: built with the
// builder that route uses (contracts.AgentSendEnvelope), on the session's own subject under
// AgentSendDedupeKey(session, idempotency key), from the message Client.Send writes its body from
// (dispatchenvoy.SendInput.EnvelopeMessage). A send that did reach the listener and the copy
// Dispatch queued are then one message under one stream id (bus.ForwardMsgID), which the stream
// stores once.
func queuedEnvelope(input dispatchenvoy.SendInput) contracts.Envelope {
	return contracts.AgentSendEnvelope(input.TargetSession, input.IdempotencyKey, input.EnvelopeMessage())
}
