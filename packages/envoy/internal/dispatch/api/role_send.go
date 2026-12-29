package api

import (
	"context"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
)

func (s *server) throughRoleService(d resolvedDelivery) bool {
	return s.deps.RoleSender != nil && routeRole(d.route) != "" && !d.checked
}

func (s *server) sendToRole(ctx context.Context, d preparedDelivery) sendOutcome {
	role := routeRole(d.route)
	envelope := rolePostEnvelope(d.resolvedDelivery, role)
	publicationID := envelope.DedupeKey
	if claim, err := contracts.RoleClaimOf(role); err == nil && d.publicationNumber != nil {
		publicationID = envoybus.KeptAttemptMsgID(envelope.DedupeKey, claim.Key, *d.publicationNumber)
	}
	request := rolesend.Request{
		Role: role, Envelope: envelope, PublicationID: publicationID,
		Projects: rolesend.Projects(d.project, ""), ConnectedOnly: d.connectedOnly, Deadline: d.deadline,
	}
	answer := s.deps.RoleSender.Send(ctx, request)
	if answer.Outcome == rolesend.Refused && answer.Reason == rolesend.TooLarge {
		s.log().Warn("dispatch: a message is too large for the role service, so it goes out again with its payload left out",
			"role", role, "idempotency_key", request.PublicationID, "error", rolesend.Words(answer.Reason))
		request.Envelope.Payload = model.StandInFrame(request.Envelope.Payload)
		answer = s.deps.RoleSender.Send(ctx, request)
	}
	outcome := sendOutcome{answer: &answer}
	switch {
	case answer.Outcome == rolesend.Delivered:
		outcome.envelopeID, outcome.reached, outcome.destination = &answer.EventID, answer.Holder, "role_forward"
	case answer.Outcome == rolesend.Stored:
		outcome.envelopeID, outcome.queued, outcome.destination = &answer.EventID, true, "role_kept"
	case answer.Reason == rolesend.ForbiddenMode && d.target.lacksMode():
		outcome.failure = d.target.ResolveError
	default:
		outcome.failure = rolesend.TellAnswer("", answer).Failure
	}
	return outcome
}

func rolePostEnvelope(d resolvedDelivery, role string) contracts.Envelope {
	message := listenerSendInput("", d.target.Delivery, d.body, "", d.urgency, d.wanted, d.frame, false).EnvelopeMessage()
	envelope := contracts.MessageEnvelope(message, contracts.RoleTopicPrefix+role, envoybus.PublishDedupePrefix+d.idempotencyKey)
	envelope.SourceEventID = envoybus.DispatchPostEventID(d.post)
	return envelope
}

func (m ResolvedMention) lacksMode() bool {
	return m.ResolveError == modeRefusalText(m.attemptSessionID, m.title, m.Delivery)
}

func (outcome sendOutcome) leftUnsent() bool {
	return outcome.notSent || outcome.answer != nil && outcome.answer.Outcome == rolesend.NotSent
}

func (outcome sendOutcome) takenByRoleService() bool {
	return outcome.answer != nil && outcome.failure == ""
}

func (outcome sendOutcome) endedByEnvoy() bool {
	return outcome.answer != nil && (outcome.answer.Outcome == rolesend.Refused || outcome.answer.Outcome == rolesend.EndedByEnvoy)
}

func (outcome sendOutcome) reachedEpoch() uint64 {
	if outcome.answer == nil || outcome.reached == "" {
		return 0
	}
	return outcome.answer.HolderEpoch
}

func (outcome sendOutcome) told(kept string) rolesend.Account {
	if outcome.answer == nil || outcome.answer.Reason == rolesend.ForbiddenMode {
		return rolesend.Tell(kept, outcome.failure)
	}
	return rolesend.TellAnswer(kept, *outcome.answer)
}
