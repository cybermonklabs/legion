package conversations

import (
	"context"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

// throughRoleService is whether a post for route goes to Envoy's role service, by the setting and not by who
// asks: a process that serves the API alone has no RoleSender.
func (s *Server) throughRoleService(route string, checked bool) bool {
	return s.Deps.RolesAtService && routeRole(route) != "" && !checked
}

// naming is m for an attempt that names session, or nobody where session is empty. The role service
// chooses the holder itself, so what Dispatch reads before a send decides nothing, and the attempt keeps
// none of it. The listener's way sends to the session that an attempt names and to no other, so one that
// was named for a read alone would lose the post at a turn to it, where that session has gone.
func (m ResolvedMention) naming(session string) ResolvedMention {
	if m.attemptSessionID != session {
		m.title = ""
	}
	m.SessionID, m.attemptSessionID, m.namesExactly = nil, session, true
	if session != "" {
		m.SessionID = &session
	}
	return m
}

// holder is the session that the read behind m found to send to, and empty where it refused one.
func (m ResolvedMention) holder() string {
	if m.ResolveError != "" {
		return ""
	}
	return core.Deref(m.SessionID)
}

func (s *Server) sendToRole(ctx context.Context, d PreparedDelivery) SendOutcome {
	role := routeRole(d.route)
	envelope := rolePostEnvelope(d.resolvedDelivery, role)
	request := rolesend.Request{
		Role: role, Envelope: envelope, PublicationID: envelope.DedupeKey,
		Projects: rolesend.Projects(d.project, ""), ConnectedOnly: d.connectedOnly, Deadline: d.deadline,
	}
	answer := s.Deps.RoleSender.Send(ctx, request)
	if answer.Outcome == rolesend.Refused && answer.Reason == rolesend.TooLarge {
		s.Log().Warn("dispatch: a message is too large for the role service, so it goes out again with the payload left out",
			"role", role, "idempotency_key", request.PublicationID)
		request.Envelope.Payload = model.StandInFrame(request.Envelope.Payload)
		answer = s.Deps.RoleSender.Send(ctx, request)
	}
	notSent := answer.Outcome == rolesend.NotSent
	outcome := SendOutcome{answer: &answer, notSent: notSent, sendMade: !notSent}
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
	message := listenerSendInput("", d.target.Delivery, d.body, "", d.urgency, d.wanted, d.frame, false, d.controllerDelivery).EnvelopeMessage()
	envelope := contracts.MessageEnvelope(message, subjectnames.RoleTopic(role), envoybus.PublishDedupePrefix+d.idempotencyKey)
	envelope.SourceEventID = envoybus.DispatchPostEventID(d.post)
	envelope.ControllerDelivery = d.controllerDelivery
	return envelope
}

func (m ResolvedMention) lacksMode() bool {
	return m.ResolveError == modeRefusalText(m.attemptSessionID, m.title, m.Delivery)
}

func (m ResolvedMention) markedRoleRetryTarget() ResolvedMention {
	if m.attemptSessionID == "" {
		return m
	}
	missing := contracts.NoLiveSession + " " + m.attemptSessionID
	if m.lacksMode() || m.ResolveError == missing || (m.redirect != nil && m.redirect.listenerAnswer.ResolveError == missing) {
		m.SessionID = new(m.attemptSessionID)
		m.ResolveError = ""
		m.redirect = nil
	}
	return m
}

// answerLost says that the role service may have taken this try. The attempt then names the holder that
// Dispatch read, since that session may have the post and may answer it.
func (outcome SendOutcome) answerLost() bool {
	return outcome.answer != nil && outcome.answer.Reason == rolesend.MaybeStored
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
