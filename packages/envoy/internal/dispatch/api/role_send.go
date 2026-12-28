//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
)

func (s *server) sendToRole(ctx context.Context, d resolvedDelivery, role string) sendOutcome {
	envelope := rolePostEnvelope(d, role)
	answer := s.deps.RoleSender.Send(ctx, rolesend.Request{
		Role: role, Envelope: envelope, PublicationID: envelope.DedupeKey,
		Projects: rolesend.Projects(d.project, ""), ConnectedOnly: d.connectedOnly, Deadline: d.deadline,
	})
	outcome := sendOutcome{answer: &answer}
	switch {
	case answer.Outcome == rolesend.Delivered:
		outcome.envelopeID, outcome.reached = &answer.EventID, answer.Holder
	case answer.Outcome == rolesend.Stored:
		outcome.envelopeID, outcome.queued = &answer.EventID, true
	case answer.Reason == rolesend.ForbiddenMode && d.target.lacksMode():
		outcome.failure = d.target.ResolveError
	default:
		outcome.failure = rolesend.TellAnswer("", answer).Failure
	}
	return outcome
}

func rolePostEnvelope(d resolvedDelivery, role string) contracts.Envelope {
	message := listenerSendInput("", d.target.Delivery, d.body, "", d.urgency, d.wanted, d.frame, false).EnvelopeMessage()
	envelope := contracts.MessageEnvelope(message, contracts.RoleTopicPrefix+role, bus.PublishDedupePrefix+d.idempotencyKey)
	envelope.SourceEventID = bus.DispatchPostEventID(d.post)
	return envelope
}

func (m ResolvedMention) lacksMode() bool {
	return m.ResolveError == modeRefusalText(m.attemptSessionID, m.title, m.Delivery)
}

func (outcome sendOutcome) leftUnsent() bool {
	return outcome.answer != nil && outcome.answer.Outcome == rolesend.NotSent
}

func (outcome sendOutcome) takenByRoleService() bool {
	return outcome.answer != nil && outcome.failure == ""
}

func intentFailure(intent model.DeliveryIntent, outcome sendOutcome) string {
	if outcome.failure == "" || routeRole(intent.Target) == "" {
		return outcome.failure
	}
	return outcome.told(deref(intent.LastError)).Failure
}

func (outcome sendOutcome) told(kept string) rolesend.Account {
	if outcome.answer == nil || outcome.answer.Reason == rolesend.ForbiddenMode {
		return rolesend.Tell(kept, outcome.failure)
	}
	return rolesend.TellAnswer(kept, *outcome.answer)
}

func undeliveredOnAnswer(intent model.DeliveryIntent, outcome sendOutcome) *rolesend.Account {
	if outcome.failure == "" || outcome.answer == nil && !waitsForItsLimit(outcome) {
		return nil
	}
	return undeliveredToRole(intent, outcome.told(deref(intent.LastError)))
}

func undeliveredToRole(intent model.DeliveryIntent, known rolesend.Account) *rolesend.Account {
	if routeRole(intent.Target) == "" {
		return nil
	}
	return &known
}
