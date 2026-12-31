package conversations

import (
	"context"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

func (s *Server) throughRoleService(route string, checked bool) bool {
	return s.Deps.RoleSender != nil && routeRole(route) != "" && !checked
}

// recordable is what an attempt keeps of the read behind m where the role service sends it. The service
// chooses the holder itself, so a read that refused decided nothing. The listener's way takes a refusal
// on the attempt for the end of its last try, and would send to the refused session alone.
func (m ResolvedMention) recordable() ResolvedMention {
	if m.ResolveError != "" {
		m.SessionID, m.attemptSessionID, m.title = nil, "", ""
	}
	return m
}

func (s *Server) sendToRole(ctx context.Context, d PreparedDelivery) SendOutcome {
	role := routeRole(d.route)
	envelope := rolePostEnvelope(d.resolvedDelivery, role)
	answer := s.Deps.RoleSender.Send(ctx, rolesend.Request{
		Role: role, Envelope: envelope, PublicationID: envelope.DedupeKey,
		Projects: rolesend.Projects(d.project, ""), ConnectedOnly: d.connectedOnly, Deadline: d.deadline,
	})
	outcome := SendOutcome{answer: &answer, sendMade: answer.Outcome != rolesend.NotSent}
	switch {
	case answer.Outcome == rolesend.Delivered:
		outcome.envelopeID, outcome.reached, outcome.destination = &answer.EventID, answer.Holder, "role_forward"
	case answer.Outcome == rolesend.Stored:
		outcome.envelopeID, outcome.queued, outcome.destination = &answer.EventID, true, "role_kept"
	case answer.Reason == rolesend.ForbiddenMode && d.target.lacksMode():
		outcome.failure, outcome.refused = d.target.ResolveError, &d.target
	default:
		outcome.failure = rolesend.TellAnswer("", answer).Failure
	}
	return outcome
}

func rolePostEnvelope(d resolvedDelivery, role string) contracts.Envelope {
	message := listenerSendInput("", d.target.Delivery, d.body, "", d.urgency, d.wanted, d.frame, false).EnvelopeMessage()
	envelope := contracts.MessageEnvelope(message, subjectnames.RoleTopic(role), envoybus.PublishDedupePrefix+d.idempotencyKey)
	envelope.SourceEventID = envoybus.DispatchPostEventID(d.post)
	return envelope
}

func (m ResolvedMention) lacksMode() bool {
	return m.ResolveError == modeRefusalText(m.attemptSessionID, m.title, m.Delivery)
}

func (outcome SendOutcome) leftUnsent() bool {
	return outcome.notSent || outcome.answer != nil && outcome.answer.Outcome == rolesend.NotSent
}

// roleServiceTookNothing says that no session can have the message by this try. The attempt then forgets
// the holder that Dispatch read for it, and the next try, at either value of the setting, goes to
// whoever holds the role by then. After a lost answer that holder may have the message, and stays.
func (outcome SendOutcome) roleServiceTookNothing() bool {
	return outcome.answer != nil && outcome.failure != "" && outcome.answer.Reason != rolesend.MaybeStored
}

func (outcome SendOutcome) takenByRoleService() bool {
	return outcome.answer != nil && outcome.failure == ""
}

func (outcome SendOutcome) told(kept string) rolesend.Account {
	if outcome.answer == nil || outcome.answer.Reason == rolesend.ForbiddenMode {
		return rolesend.Tell(kept, outcome.failure)
	}
	return rolesend.TellAnswer(kept, *outcome.answer)
}
