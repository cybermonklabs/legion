package conversations

import (
	"context"
	"time"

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
		m.title, m.holderEpoch = "", 0
	}
	m.SessionID, m.attemptSessionID, m.namesExactly = nil, session, true
	if session != "" {
		m.SessionID = &session
	}
	return m
}

// holder is the session that the read behind m found to send to, and empty where it refused one or the attempt names none.
func (m ResolvedMention) holder() string {
	if m.ResolveError != "" || m.namesNobody {
		return ""
	}
	return core.Deref(m.SessionID)
}

// holderRead is who holds m's role by the read behind m, also a session that the read refused, and the epoch of its
// claim. The session is empty for nobody, and nil where the read had no answer. The epoch is nil where the read told
// none.
func (m ResolvedMention) holderRead() (session *string, epoch *int64) {
	if m.attemptSessionID == "" && !m.nobodyHolds {
		return nil, nil
	}
	if m.holderEpoch != 0 {
		epoch = new(int64(m.holderEpoch))
	}
	return &m.attemptSessionID, epoch
}

func (s *Server) sendToRole(ctx context.Context, d PreparedDelivery) SendOutcome {
	role := routeRole(d.route)
	envelope := rolePostEnvelope(d.resolvedDelivery, role)
	sentAt := time.Now()
	number := 1
	if d.publicationNumber != nil {
		number = *d.publicationNumber
	}
	request := rolesend.Request{
		Role: role, Envelope: envelope, PublicationID: postPublicationID(envelope.DedupeKey, role, number),
		Projects: rolesend.Projects(d.project, ""), ConnectedOnly: d.connectedOnly, Deadline: d.deadline,
	}
	answer := s.Deps.RoleSender.Send(ctx, request)
	payloadLeftOut := false
	if answer.RefusedForSize() {
		s.Log().Warn("dispatch: a message is too large for the role service, so it goes out again with the payload left out",
			"role", role, "idempotency_key", d.idempotencyKey)
		request.Envelope.Payload = model.StandInFrame(request.Envelope.Payload)
		if !answer.NeverLeft {
			payloadLeftOut, request.PublicationID = true, postPublicationID(envelope.DedupeKey, role, number+1)
		}
		sentAt = time.Now()
		answer = s.Deps.RoleSender.Send(ctx, request)
	}
	notSent := answer.Outcome == rolesend.NotSent
	outcome := SendOutcome{
		answer: &answer, notSent: notSent, sendMade: !notSent, roundTrip: time.Since(sentAt), payloadLeftOut: payloadLeftOut,
	}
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

func postPublicationID(dedupeKey, role string, number int) string {
	claim, err := contracts.RoleClaimOf(role)
	if err != nil || number == 1 {
		return dedupeKey
	}
	return envoybus.KeptAttemptMsgID(dedupeKey, claim.Key, number)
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

// answerLost says that the role service may have taken this try. The attempt then names the holder that
// Dispatch read, since that session may have the post and may answer it.
func (outcome SendOutcome) answerLost() bool {
	return outcome.answer != nil && outcome.answer.MayBeStored()
}

func (outcome SendOutcome) takenByRoleService() bool {
	return outcome.answer != nil && outcome.failure == ""
}

func (outcome SendOutcome) endedByEnvoy() bool {
	return outcome.answer != nil && (outcome.answer.Outcome == rolesend.Refused || outcome.answer.Outcome == rolesend.EndedByEnvoy)
}

func (outcome SendOutcome) reachedEpoch() uint64 {
	if outcome.answer == nil || outcome.reached == "" {
		return 0
	}
	return outcome.answer.HolderEpoch
}

func (outcome SendOutcome) told(kept string) rolesend.Account {
	if outcome.answer == nil {
		return rolesend.Tell(kept, outcome.failure)
	}
	told := rolesend.TellAnswer(kept, *outcome.answer)
	if outcome.answer.Reason == rolesend.ForbiddenMode {
		told.Failure = rolesend.Tell(kept, outcome.failure).Failure
	}
	return told
}
