package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"
	"github.com/nats-io/nuid"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type roleServiceCaller struct {
	id, contextID, replyPrefix string
	ceiling                    native.CanonicalScope
}

func roleServiceCallerOf(machine string) (roleServiceCaller, error) {
	id := bus.ListenerSpelling(machine)
	ceiling := native.CanonicalScope{Scope: native.RoleScopeAll, Projects: []string{}}
	contextID, err := native.ListenerContextID(id, ceiling)
	if err != nil {
		return roleServiceCaller{}, err
	}
	prefix, err := native.RoleServiceReplyPrefix(native.RoleCallerListener, id, contextID)
	if err != nil {
		return roleServiceCaller{}, err
	}
	return roleServiceCaller{id: id, contextID: contextID, replyPrefix: prefix, ceiling: ceiling}, nil
}

func (c roleServiceCaller) request(ctx context.Context, conn *nats.Conn, subject string, body []byte) (*nats.Msg, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !conn.IsConnected() {
		return nil, nats.ErrConnectionClosed
	}
	inbox := c.replyPrefix + "." + nuid.Next()
	sub, err := conn.SubscribeSync(inbox)
	if err != nil {
		return nil, err
	}
	defer sub.Unsubscribe()
	if err := conn.PublishMsg(&nats.Msg{Subject: subject, Reply: inbox, Data: body}); err != nil {
		return nil, err
	}
	reply, err := sub.NextMsgWithContext(ctx)
	if err == nil && len(reply.Data) == 0 && reply.Header.Get("Status") == "503" {
		return nil, nats.ErrNoResponders
	}
	return reply, err
}

type roleServiceRejection struct {
	status  int
	message string
}

func (e *roleServiceRejection) Error() string { return e.message }

func (c roleServiceCaller) send(ctx context.Context, conn *nats.Conn, request native.RoleSendRequest) (native.RoleSendAnswer, error) {
	subject, err := native.RoleSendSubject(native.RoleCallerListener, c.id, c.contextID)
	if err != nil {
		return native.RoleSendAnswer{}, err
	}
	request.Authority.Ceiling = &c.ceiling
	body, err := native.EncodeRoleSendRequest(request)
	if err != nil {
		return native.RoleSendAnswer{}, fmt.Errorf("%w: %w", bus.ErrTooLarge, err)
	}
	if limit := conn.MaxPayload(); int64(len(body)) > limit {
		return native.RoleSendAnswer{}, fmt.Errorf("%w: a role send request of %d bytes against the server's max payload of %d bytes", bus.ErrTooLarge, len(body), limit)
	}
	unanswered := func(err error) (native.RoleSendAnswer, error) {
		return native.RoleSendAnswer{}, fmt.Errorf("%w: the role service gave no answer to this send: %w", bus.ErrUnacknowledged, err)
	}
	reply, err := c.request(ctx, conn, subject, body)
	if err != nil {
		return unanswered(err)
	}
	if code := reply.Header.Get(micro.ErrorCodeHeader); code != "" {
		message := reply.Header.Get(micro.ErrorHeader)
		switch code {
		case "400":
			return native.RoleSendAnswer{}, &roleServiceRejection{status: http.StatusBadRequest, message: message}
		case "403":
			return native.RoleSendAnswer{}, &roleServiceRejection{status: http.StatusForbidden, message: message}
		}
		return unanswered(errors.New(message))
	}
	answer, err := native.DecodeRoleSendAnswer(reply.Data)
	if err != nil {
		return unanswered(err)
	}
	if answer.PublicationID != request.PublicationID {
		return unanswered(errors.New("its answer names another publication"))
	}
	return answer, nil
}

func delegatedSender(r *http.Request) *native.VerifiedDelegatedCaller {
	caller, ok := brokerCaller(r)
	if !ok || caller.Delegated {
		return nil
	}
	delegated := &native.VerifiedDelegatedCaller{
		Kind: native.RoleCallerSession, Identity: caller.Session, Session: caller.Session,
		Scope: native.CanonicalScope{Scope: caller.ProjectScope, ReadOnly: caller.ReadOnly, ApproveOnly: caller.ApproveOnly, Projects: caller.Projects},
	}
	if daemonCaller(r) {
		delegated.Kind, delegated.Session = native.RoleCallerDaemon, ""
	}
	ceiling := native.CanonicalScope{Scope: native.RoleScopeAll}
	if _, err := native.EncodeRoleRequestAuthority(native.RoleRequestAuthority{Ceiling: &ceiling, Delegated: delegated}); err != nil {
		return nil
	}
	return delegated
}

func (s *roleSend) delegable() bool {
	switch {
	case s.sender.delegated != nil:
		return true
	case s.sender.fromDispatch:
		s.refused(turnNotAcquiredError{err: errRoleWritesRetired})
	default:
		s.record.refuse(s.w, http.StatusForbidden, outcomeCapabilityRefused,
			"the role service takes a role message only from a session that a secrets-broker access token proves, and this request presents none")
		s.settle(sendFailed)
	}
	return false
}

func (s *roleSend) roleServiceRequest() (native.RoleSendRequest, error) {
	claim, err := contracts.RoleClaimOf(s.role)
	if err != nil {
		return native.RoleSendRequest{}, fmt.Errorf("%w: %w", bus.ErrRefused, err)
	}
	if _, err := native.RoleMailboxSubject(claim.Project, claim.Role); err != nil {
		return native.RoleSendRequest{}, fmt.Errorf("%w: %w", bus.ErrRefused, err)
	}
	publicationID := strings.TrimPrefix(s.item.DedupeKey, bus.PublishDedupePrefix)
	if publicationID == "" || len(publicationID) > native.RoleServiceTextMaxBytes {
		return native.RoleSendRequest{}, fmt.Errorf("%w: a key of %d bytes, outside 1 to %d", bus.ErrRefused, len(publicationID), native.RoleServiceTextMaxBytes)
	}
	envelope, err := json.Marshal(s.item)
	if err != nil {
		return native.RoleSendRequest{}, fmt.Errorf("%w: %w", bus.ErrRefused, err)
	}
	mode := native.RoleDeliveryOrdinary
	if s.connectedOnly || !s.keep {
		mode = native.RoleDeliveryConnectedOnly
	}
	return native.RoleSendRequest{
		PublicationID: publicationID, Role: claim.Role, Project: claim.Project, Envelope: envelope, DeliveryMode: mode,
		Authority: native.RoleRequestAuthority{Delegated: s.sender.delegated},
	}, nil
}

func (s *roleSend) askRoleService(ctx context.Context, first roles.Resolution) {
	if first.State == roles.Live {
		s.hold(first)
		if s.settledBeforeForward(ctx, first.Entry) {
			return
		}
	} else if !s.connectedOnly && s.handedOff(first) {
		return
	}
	request, err := s.roleServiceRequest()
	if err != nil {
		s.refused(err)
		return
	}
	caller, err := roleServiceCallerOf(s.d.delivery.machineID)
	if err != nil {
		s.refused(err)
		return
	}
	s.attempts++
	answer, err := caller.send(ctx, s.d.client.Connection(), request)
	var rejection *roleServiceRejection
	switch {
	case errors.As(err, &rejection):
		outcome := outcomeInvalidRequest
		if rejection.status == http.StatusForbidden {
			outcome = outcomeCapabilityRefused
		}
		s.record.refuse(s.w, rejection.status, outcome, rejection.message)
		s.settle(sendFailed)
	case mayHaveStored(err):
		s.record.charge.stored()
		s.maybeStored(err)
	case err != nil:
		s.refused(err)
	default:
		s.answerRoleService(ctx, answer, first)
	}
}

func (s *roleSend) answerRoleService(ctx context.Context, answer native.RoleSendAnswer, first roles.Resolution) {
	switch answer.Outcome {
	case native.RoleSendOutcomeDelivered:
		s.record.charge.stored()
		s.hold(answeredHolder(roles.Live, answer.Holder, first))
		if held, _, read := s.roleServiceCopy(ctx, contracts.LegacyAgentSubject(s.holder), contracts.RoleForwardDedupeKey(s.item, s.holder), answer.Sequence); read {
			s.deliveredCopy(held, s.holder, sendDelivered)
		}
	case native.RoleSendOutcomeStored:
		held, until, read := s.roleServiceCopy(ctx, bus.KeptRoleSubject(s.role), s.item.DedupeKey, answer.Sequence)
		if !read {
			return
		}
		s.record.charge.stored()
		if first.State == roles.Live {
			var err error
			if first, err = s.resolve(ctx); err != nil || first.State == roles.Live {
				first = roles.Resolution{}
			}
		}
		s.kept(first, keptRoleCopy{item: held, until: until, sequence: answer.Sequence, repeat: held.EventID != s.item.EventID})
	case native.RoleSendOutcomeRefused:
		s.refusedByRoleService(answer, first)
	default:
		s.roleServiceUnavailable(answer)
	}
}

func answeredHolder(state roles.State, holder *native.RoleSendHolder, first roles.Resolution) roles.Resolution {
	result := first
	if holder.Session != first.Holder {
		result = roles.Resolution{Holder: holder.Session, HolderClientInstanceID: holder.Process, HolderEpoch: holder.HolderEpoch}
	}
	result.State, result.HolderState = state, session.State(holder.HolderState)
	return result
}

func (s *roleSend) roleServiceCopy(ctx context.Context, subject, dedupeKey string, sequence uint64) (held contracts.Envelope, until int64, read bool) {
	stored, err := s.d.client.NextStoredMessage(ctx, subject, sequence)
	if err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
		s.record.charge.stored()
		s.refused(mayBeOwnUnread{fmt.Errorf("%w: read sequence %d of %s: %w", errStoredCopyUnread, sequence, subject, err)})
		return contracts.Envelope{}, 0, false
	}
	if err != nil || stored.Sequence != sequence || json.Unmarshal(stored.Data, &held) != nil || held.DedupeKey != dedupeKey {
		return s.item, 0, true
	}
	return held, keptCopyDeadline(stored).UnixMilli(), true
}

func (s *roleSend) refusedByRoleService(answer native.RoleSendAnswer, first roles.Resolution) {
	miss := roles.Resolution{State: roles.Unclaimed}
	if answer.Holder != nil {
		miss = answeredHolder(roles.Lapsed, answer.Holder, first)
	} else if first.State == roles.Unclaimed || first.State == roles.Lapsed && answer.Reason == native.RoleSendRefusalNoSourceSession {
		miss = first
	}
	refuse := s.record.refuseRoleHolder
	switch answer.Reason {
	case native.RoleSendRefusalUnclaimed, native.RoleSendRefusalHolderLapsed:
	case native.RoleSendRefusalNoSourceSession:
		refuse = s.record.refuseRoleNoSourceSession
	case native.RoleSendRefusalSessionStopped:
		if s.connectedOnly || s.keep {
			s.refuseStopped()
			return
		}
	case native.RoleSendRefusalSenderMismatch, native.RoleSendRefusalForbiddenCaller, native.RoleSendRefusalForbiddenMode:
		s.record.refuse(s.w, http.StatusForbidden, outcomeCapabilityRefused,
			fmt.Sprintf("the role service refused the message to role %s: %s", s.role, answer.Reason))
		s.settle(sendFailed)
		return
	case native.RoleSendRefusalTooLarge:
		s.refused(fmt.Errorf("%w: the role service refused the message to role %s", bus.ErrTooLarge, s.role))
		return
	default:
		s.record.refuse(s.w, http.StatusConflict, outcomeDeliveryFailed,
			fmt.Sprintf("the role service ended the message to role %s: %s; use a new key to send it again", s.role, answer.Reason))
		s.settle(sendDeliveryFailed)
		return
	}
	reportRoleWake(s.d, s.d.delivery.logger, s.role, false)
	s.record.charge.woke()
	s.refuseMiss(miss, refuse)
}

func (s *roleSend) roleServiceUnavailable(answer native.RoleSendAnswer) {
	if answer.Reason != native.RoleUnavailableSenderRateLimited {
		s.record.charge.stored()
		reason := answer.Reason
		if reason == "" {
			reason = native.RoleSendOutcomeUnavailable
		}
		s.maybeStored(fmt.Errorf("%w: the role service has not settled the message to role %s (%s)", bus.ErrUnacknowledged, s.role, reason))
		return
	}
	wait := int((time.Duration(answer.RetryAfterMS)*time.Millisecond + time.Second - 1) / time.Second)
	s.w.Header().Set("Retry-After", strconv.Itoa(wait))
	s.record.refuseWith(s.w, http.StatusTooManyRequests, outcomeSenderRateLimited, listenerwire.SenderRateLimited{
		Error: fmt.Sprintf("Your sending is rate limited. This message was not sent. The role service's sender budget is spent. You can send it again after %s.",
			quantity(wait, "second", "seconds")),
		Reason:            string(outcomeSenderRateLimited),
		RetryAfterSeconds: wait,
	})
	s.settle(sendFailed)
}
