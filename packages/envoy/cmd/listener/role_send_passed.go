package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const roleSendsTooLargeMetric = "envoy_listener_role_sends_too_large_for_service_total"

const roleSendMeasuredFrom = native.RoleServiceRequestMaxBytes / 8

func newRoleSendsTooLarge(met *metrics.Registry) *metrics.Counter {
	return met.NewCounter(roleSendsTooLargeMetric, "Role sends that are too large for the role service, by the kind of their caller and by who serves the role: the listener still delivers one to a role of its own, and one to a role of the service is refused")
}

func (s *roleSend) passedCaller(r *http.Request) (roleCaller, error) {
	session := s.item.SourceSession
	if token, proved := brokerCaller(r); proved && token.Session != "" {
		session = token.Session
	}
	return callerForRoleService(r, session, "")
}

func (s *roleSend) passedRequest(caller roleCaller) (native.RoleSendRequest, error) {
	name, err := contracts.RoleClaimOf(s.role)
	if err != nil {
		return native.RoleSendRequest{}, err
	}
	item := s.item
	if caller.Kind == native.RoleCallerUnnamed {
		item.DedupeKey += "." + textDigest(item)
	}
	envelope, err := json.Marshal(item)
	if err != nil {
		return native.RoleSendRequest{}, err
	}
	projects := contracts.SubjectProjects(item.Topic)
	slices.Sort(projects)
	mode := native.RoleDeliveryOrdinary
	if s.connectedOnly {
		mode = native.RoleDeliveryConnectedOnly
	}
	return native.RoleSendRequest{
		PublicationID: item.DedupeKey, Role: name.Role, Project: name.Project, Projects: projects, Envelope: envelope, DeliveryMode: mode,
	}, nil
}

func textDigest(item contracts.Envelope) string {
	text := sha256.New()
	for _, part := range []string{item.Topic, item.PayloadSummary, item.Payload} {
		_, _ = fmt.Fprintf(text, "%d:%s", len(part), part)
	}
	return hex.EncodeToString(text.Sum(nil))
}

func (s *roleSend) countTooLarge(r *http.Request) {
	texts := len(s.item.Payload) + len(s.item.PayloadSummary) + len(s.item.InReplyTo) + len(s.item.Supersedes)
	if s.d.sides == nil || s.d.sides.service == nil || s.vouched != nil || texts < roleSendMeasuredFrom {
		return
	}
	caller, err := s.passedCaller(r)
	if err != nil {
		return
	}
	if request, err := s.passedRequest(caller); err == nil && s.d.sides.service.tooLarge(caller, request, s.d.privateProjects.public) {
		s.noteTooLarge(caller, roles.GroupListener)
	}
}

func (s *roleSend) noteTooLarge(caller roleCaller, side roles.GroupSide) {
	s.d.roleSendsTooLarge.Inc([2]string{"caller_kind", caller.Kind}, [2]string{"side", string(side)})
}

func (s *roleSend) pass(r *http.Request, request listenerwire.PublishRequest, side roleSide) {
	s.record.writeRoleSend()
	if s.vouched == nil && (s.item.Source == "dispatch" || fromDispatch(r, s.d.dispatchPrincipal)) {
		s.d.delivery.logger.Error("listener got a message of Dispatch for a role that the listener does not serve; Dispatch must send to the role service itself, and tries this message again until it does",
			slog.String("role", s.role), slog.String("event_id", s.item.EventID))
		s.notPassed(s.d.sides.away(s.role, roleDispatchLate))
		return
	}
	if s.record.handedOver() || !side.service() {
		s.notPassed(s.d.sides.away(s.role, side.away))
		return
	}
	caller, err := s.passedCaller(r)
	unknown := ""
	switch {
	case request.KeepFor != "":
		unknown = keepForField
	case !s.keep && caller.Kind != native.RoleCallerDaemon && caller.Kind != native.RoleCallerUnnamed:
		unknown = "keep"
	}
	if unknown != "" {
		s.record.refuse(s.w, http.StatusBadRequest, outcomeInvalidRequest,
			fmt.Sprintf("%s is not taken for role %s: the role service serves it, and keeps each message by its own rule", unknown, s.role), unknown)
		s.settle(sendFailed)
		return
	}
	if err != nil {
		s.notPassed(err)
		return
	}
	s.stamp()
	if err := s.d.stampedTooLarge(s.item); err != nil {
		s.refused(err)
		return
	}
	send, err := s.passedRequest(caller)
	if err != nil {
		s.notPassed(err)
		return
	}
	s.attempts++
	answer, err := s.d.sides.service.send(s.ctx, caller, send)
	if errors.Is(err, errRoleCallTooLarge) || answer.Reason == native.RoleSendRefusalTooLarge {
		s.noteTooLarge(caller, roles.GroupService)
	}
	if err != nil {
		if errors.Is(err, errRoleServiceSilent) {
			s.record.charge.stored()
		}
		s.notPassed(s.d.sides.unsure(s.role, err))
		return
	}
	if answer.Outcome == native.RoleSendOutcomeRefused && answer.Reason == native.RoleSendRefusalNoSourceSession {
		s.passedForNobody(side)
		return
	}
	s.answerPassed(answer)
}

func (s *roleSend) passedForNobody(side roleSide) {
	held, err := s.d.resolveAtService(s.ctx, nil, s.role, side)
	if err != nil {
		s.notPassed(unresolvedHolder(s.record.logger, s.role, err))
		return
	}
	if held.State == roles.Live {
		held.State, held.HolderState = roles.Lapsed, session.Unresponsive
	}
	shown := s.shownHolder(held)
	if shown.State == roles.Unclaimed && held.State != roles.Unclaimed {
		s.notPassed(s.d.sides.later(s.role, 0, "it cannot say now who holds the role"))
		return
	}
	held = shown
	s.holder, s.holderEpoch, s.shown = held.Holder, held.HolderEpoch, held
	outcome := sendHolderLapsed
	if held.State == roles.Unclaimed {
		outcome = sendUnclaimed
	}
	refuse := s.record.refuseRoleNoSourceSession
	if !s.keep {
		refuse = s.record.refuseRoleHolder
	}
	s.refuseWithHolder(refuse, outcome, held)
}

func (s *roleSend) refuseWithHolder(refuse func(http.ResponseWriter, string, roles.Resolution, []string), outcome sendOutcome, held roles.Resolution) {
	var sameName []string
	if outcome == sendUnclaimed {
		sameName = s.heldUnderProjects()
	}
	refuse(s.w, s.role, held, sameName)
	s.settle(outcome)
}

func (s *roleSend) notPassed(err error) {
	if away, ok := awayOf(err); ok {
		s.record.refuseBusUnavailable(s.w, away)
	} else if status, ok := writeRoleActRefused(s.w, err, roleActSend); ok {
		outcome := outcomeInvalidRequest
		switch status {
		case http.StatusForbidden:
			outcome = outcomeCapabilityRefused
		case http.StatusRequestEntityTooLarge:
			outcome = outcomeTooLarge
		}
		s.record.write(status, outcome)
	} else {
		s.record.refuseBusUnavailable(s.w, err)
	}
	s.settle(sendFailed)
}

func (s *roleSend) answerPassed(answer native.RoleSendAnswer) {
	s.item.EventID = answer.EventID
	held := roles.Resolution{State: roles.Unclaimed}
	if h := answer.Holder; h != nil && s.shownRecipient(h.Session) != "" {
		held = roles.Resolution{
			State: roles.Lapsed, Holder: h.Session, HolderState: session.State(h.HolderState), HolderClientInstanceID: h.Process, HolderEpoch: h.HolderEpoch,
		}
		if held.HolderState == session.Live {
			held.State = roles.Live
		}
	}
	s.holder, s.holderEpoch, s.shown = held.Holder, held.HolderEpoch, held
	switch answer.Outcome {
	case native.RoleSendOutcomeDelivered:
		s.record.charge.stored()
		s.item.HolderEpoch = envelopeHolderEpoch(held.HolderEpoch)
		s.delivered(sendDelivered, held, held.Holder)
	case native.RoleSendOutcomeStored:
		s.record.charge.stored()
		status := http.StatusOK
		if s.keep {
			status = http.StatusAccepted
		}
		s.record.acceptWith(s.w, status, listenerwire.PublishResponse{
			Envelope: s.sender.authorization.envelope(s.item), ExpectsReply: expectsReplyAnswer(s.expectsReply, s.item.ExpectsReply),
			Kept: s.keep, Warnings: s.warnings,
		})
		s.settle(sendKept)
	case native.RoleSendOutcomeEnded:
		s.record.refuse(s.w, http.StatusGone, outcomeRoleMessageEnded, fmt.Sprintf(
			"envoy: the message to role %s under this key has ended unread (%s); a repeat stores nothing, so send it under a new key if it still matters", s.role, answer.Reason))
		s.settle(sendFailed)
	case native.RoleSendOutcomeRefused:
		s.passedRefused(answer.Reason, held)
	default:
		s.passedUnavailable(answer)
	}
}

func (s *roleSend) passedUnavailable(answer native.RoleSendAnswer) {
	retry := time.Duration(answer.RetryAfterMS) * time.Millisecond
	if answer.Reason == native.RoleUnavailableSenderRateLimited {
		seconds := max(1, int((retry+time.Second-1)/time.Second))
		s.w.Header().Set("Retry-After", strconv.Itoa(seconds))
		s.record.refuseWith(s.w, http.StatusTooManyRequests, outcomeSenderRateLimited, listenerwire.SenderRateLimited{
			Error:  fmt.Sprintf("Your sending is rate limited. This message was not sent. You can send it again after %s.", quantity(seconds, "second", "seconds")),
			Reason: string(outcomeSenderRateLimited), RetryAfterSeconds: seconds,
		})
		s.settle(sendFailed)
		return
	}
	away := s.d.sides.away(s.role, roleServiceMutes)
	away.cause, away.maybeDone = errors.New("it took no message now"), answer.Reason == native.RoleUnavailableMaybeStored
	if away.maybeDone {
		s.record.charge.stored()
		away.cause = errors.New("it does not know whether the message is stored")
	}
	if retry != 0 {
		away.retry = retry
	}
	s.notPassed(away)
}

func (s *roleSend) passedRefused(reason string, held roles.Resolution) {
	outcome := sendFailed
	switch reason {
	case native.RoleSendRefusalUnclaimed:
		s.refuseWithHolder(s.record.refuseRoleHolder, sendUnclaimed, roles.Resolution{State: roles.Unclaimed})
		return
	case native.RoleSendRefusalHolderLapsed:
		s.refuseWithHolder(s.record.refuseRoleHolder, sendHolderLapsed, held)
		return
	case native.RoleSendRefusalSessionStopped:
		s.record.refuse(s.w, http.StatusConflict, outcomeSessionStopped,
			fmt.Sprintf("role %s has no live holder, and a publish that asks for a running session keeps nothing", s.role))
	case native.RoleSendRefusalForbiddenMode:
		outcome = sendCapability
		s.record.refuseWith(s.w, http.StatusForbidden, outcomeCapabilityRefused, listenerwire.CapabilityRefusal{
			Error: fmt.Sprintf("the holder of role %s cannot take this message's delivery mode", s.role), Reason: string(sendCapability), Holder: held.Holder,
		})
	case native.RoleSendRefusalKeyTaken:
		s.record.refuse(s.w, http.StatusConflict, outcomeForwardKeyConflict,
			fmt.Sprintf("envoy: this key already names another message to role %s, so nothing was stored; send this one under a key of its own", s.role))
	case native.RoleSendRefusalTooLarge:
		s.record.refuse(s.w, http.StatusRequestEntityTooLarge, outcomeTooLarge, fmt.Sprintf("the message is larger than the role service keeps for role %s", s.role))
	case native.RoleSendRefusalTopicNotInProject:
		s.record.refuse(s.w, http.StatusForbidden, outcomeNotInProject,
			fmt.Sprintf("role %s works for a project that this request's credential does not name", s.role), "topic")
	default:
		s.record.refuse(s.w, http.StatusForbidden, outcomeCapabilityRefused, fmt.Sprintf("the role service refuses this sender for role %s: %s", s.role, reason))
	}
	s.settle(outcome)
}
