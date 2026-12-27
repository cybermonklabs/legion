package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const listenerRefusedMode = "capability"

// Pass is the Sender that hands each send to one listener over one NATS request and answers what
// the listener answered.
type Pass struct {
	conn   *nats.Conn
	logger *slog.Logger
	sends  *Sends
	wait   time.Duration
}

// NewPass is the Pass that hands over on conn. It waits native.RolePassWait for a listener's answer.
func NewPass(conn *nats.Conn, logger *slog.Logger, sends *Sends) *Pass {
	return &Pass{conn: conn, logger: logger, sends: sends, wait: native.RolePassWait}
}

type ended struct {
	answer         native.RoleSendAnswer
	err            error
	reason         string
	listenerStatus int
}

func (e ended) outcome() string {
	if e.err != nil {
		return outcomeError
	}
	return e.answer.Outcome
}

func (e ended) handover() string {
	switch {
	case e.reason == noListener || e.reason == noAnswer || e.reason == unreadableAnswer:
		return e.reason
	case e.listenerStatus != 0:
		return "answered"
	}
	return "none"
}

// Send hands the send over once its envelope is checked against its caller, and counts and logs it.
func (p *Pass) Send(ctx context.Context, caller Caller, request native.RoleSendRequest) (native.RoleSendAnswer, error) {
	begun := time.Now()
	end := p.handOver(ctx, caller, request)
	p.sends.count(end.outcome(), end.reason)
	level := slog.LevelInfo
	attrs := append(callerAttrs(caller),
		slog.String("publication_id", request.PublicationID),
		slog.String("outcome", end.outcome()),
		slog.String("reason", end.reason),
		slog.String("handover", end.handover()),
		slog.Int("listener_status", end.listenerStatus),
		slog.String("elapsed", time.Since(begun).String()))
	if end.err != nil {
		attrs = append(attrs, slog.String("error", end.err.Error()))
	}
	if end.err != nil || end.answer.Outcome == native.RoleSendOutcomeUnavailable {
		level = slog.LevelWarn
	}
	p.logger.LogAttrs(ctx, level, "role send", attrs...)
	return end.answer, end.err
}

func callerAttrs(caller Caller) []slog.Attr {
	attrs := []slog.Attr{
		slog.String("caller_kind", cmp.Or(caller.Verified.Kind, caller.Subject.Kind)),
		slog.String("caller", cmp.Or(caller.Verified.Identity, caller.Subject.Identity)),
	}
	if caller.Verified.Kind != "" && caller.Verified.Kind != caller.Subject.Kind {
		attrs = append(attrs, slog.String("through_listener", caller.Subject.Identity))
	}
	return attrs
}

func (p *Pass) handOver(ctx context.Context, caller Caller, request native.RoleSendRequest) ended {
	stated, fault := checkMessage(caller.Verified.Kind, request)
	if fault != nil {
		return ended{err: fault, reason: invalidRequest}
	}
	if len(request.Projects) > len(caller.Verified.Scope.Projects) {
		return refused(request, native.RoleSendRefusalForbiddenCaller)
	}
	if refusal := refusalOf(caller.Verified, stated); refusal != "" {
		return refused(request, refusal)
	}
	body, err := native.EncodeRolePassRequest(native.RolePassRequest{
		PublicationID: request.PublicationID, Envelope: request.Envelope, DeliveryMode: request.DeliveryMode, Caller: caller.Verified,
	})
	if err != nil {
		return ended{err: &RequestError{Status: http.StatusBadRequest, Message: err.Error()}, reason: invalidRequest}
	}
	if !p.conn.IsConnected() {
		return unavailable(request, "", noConnection)
	}
	if int64(len(body)) > p.conn.MaxPayload() {
		return refused(request, native.RoleSendRefusalTooLarge)
	}
	ctx, cancel := context.WithTimeout(ctx, p.wait)
	defer cancel()
	reply, err := p.conn.RequestWithContext(ctx, native.RolePassSubject, body)
	switch {
	case errors.Is(err, nats.ErrNoResponders):
		return unavailable(request, "", noListener)
	case err != nil:
		return unavailable(request, native.RoleUnavailableMaybeStored, noAnswer)
	}
	passed, err := native.DecodeRolePassAnswer(reply.Data)
	if err != nil {
		return unavailable(request, native.RoleUnavailableMaybeStored, unreadableAnswer)
	}
	end := listenerEnded(caller.Verified.Kind, request, stated, passed)
	if end.err == nil {
		if _, err := native.EncodeRoleSendAnswer(end.answer); err != nil {
			end = unavailable(request, native.RoleUnavailableMaybeStored, unreadableAnswer)
		}
	}
	end.listenerStatus = passed.Status
	return end
}

func refused(request native.RoleSendRequest, reason string) ended {
	return ended{
		answer: native.RoleSendAnswer{PublicationID: request.PublicationID, Outcome: native.RoleSendOutcomeRefused, Reason: reason},
		reason: reason,
	}
}

func unavailable(request native.RoleSendRequest, wireReason, reason string) ended {
	return ended{
		answer: native.RoleSendAnswer{
			PublicationID: request.PublicationID, Outcome: native.RoleSendOutcomeUnavailable, Reason: wireReason, RetryAfterMS: native.RoleUnavailableRetryMS,
		},
		reason: reason,
	}
}

func listenerEnded(kind string, request native.RoleSendRequest, stated statedEnvelope, passed native.RolePassAnswer) ended {
	switch passed.Status {
	case http.StatusOK, http.StatusAccepted:
		return listenerTook(request, passed)
	case http.StatusRequestEntityTooLarge:
		return refused(request, native.RoleSendRefusalTooLarge)
	case http.StatusTooManyRequests:
		end := unavailable(request, native.RoleUnavailableSenderRateLimited, native.RoleUnavailableSenderRateLimited)
		end.answer.RetryAfterMS = cmp.Or(passed.RetryAfterMS, end.answer.RetryAfterMS)
		return end
	}
	var body listenerwire.RoleRefusal
	_ = json.Unmarshal(passed.Body, &body)
	switch {
	case passed.Status == http.StatusNotFound && keepTellsNobody(kind, request, stated):
		return refused(request, native.RoleSendRefusalNoSourceSession)
	case passed.Status == http.StatusNotFound && body.Reason == native.RoleSendRefusalUnclaimed:
		return refused(request, native.RoleSendRefusalUnclaimed)
	case passed.Status == http.StatusNotFound && body.Reason == native.RoleSendRefusalHolderLapsed && body.Holder != "":
		end := refused(request, native.RoleSendRefusalHolderLapsed)
		end.answer.Holder = &native.RoleSendHolder{
			Session: body.Holder, Process: body.ClientInstanceID, HolderEpoch: body.HolderEpoch, HolderState: string(body.HolderState),
		}
		return end
	case passed.Status == http.StatusConflict && request.DeliveryMode == native.RoleDeliveryConnectedOnly:
		return refused(request, native.RoleSendRefusalSessionStopped)
	case passed.Status == http.StatusForbidden && body.Reason == listenerRefusedMode:
		return refused(request, native.RoleSendRefusalForbiddenMode)
	case passed.Status == http.StatusForbidden && body.Reason == native.RoleSendRefusalTopicNotInProject:
		return refused(request, native.RoleSendRefusalTopicNotInProject)
	case body.Code == listenerwire.CodeMaybeStored:
		return unavailable(request, native.RoleUnavailableMaybeStored, listenerMaybeStored)
	case strings.HasPrefix(body.Error, listenerwire.PublishDeniedPrefix):
		return unavailable(request, "", listenerPublishDenied)
	case passed.Status == http.StatusServiceUnavailable:
		return unavailable(request, "", listenerUnavailable)
	case passed.Status >= http.StatusInternalServerError:
		return unavailable(request, "", listenerFailed)
	}
	return ended{
		err:    &RequestError{Status: passed.Status, Message: cmp.Or(body.Error, http.StatusText(passed.Status), "refused by the listener")},
		reason: listenerRefused,
	}
}

func listenerTook(request native.RoleSendRequest, passed native.RolePassAnswer) ended {
	var taken listenerwire.PublishResponse
	if json.Unmarshal(passed.Body, &taken) != nil || taken.EventID == "" {
		return unavailable(request, native.RoleUnavailableMaybeStored, unreadableAnswer)
	}
	if taken.Duplicate && taken.Source == "" {
		return refused(request, native.RoleSendRefusalKeyTaken)
	}
	answer := native.RoleSendAnswer{PublicationID: request.PublicationID, Outcome: native.RoleSendOutcomeStored, EventID: taken.EventID}
	if passed.Status == http.StatusAccepted {
		return ended{answer: answer}
	}
	answer.Outcome = native.RoleSendOutcomeDelivered
	if session := cmp.Or(taken.Holder, taken.Recipient); session != "" {
		answer.Holder = &native.RoleSendHolder{Session: session, HolderState: string(taken.HolderState)}
		if taken.Holder != "" && taken.HolderEpoch != nil {
			answer.Holder.HolderEpoch = uint64(*taken.HolderEpoch)
		}
	}
	return ended{answer: answer}
}

func keepTellsNobody(kind string, request native.RoleSendRequest, stated statedEnvelope) bool {
	return kind != native.RoleCallerDaemon && request.DeliveryMode == native.RoleDeliveryOrdinary && bus.ClassifyKeptCopy(contracts.Envelope{
		Source: stated.Source, SourceSession: stated.SourceSession, SourceEventID: stated.SourceEventID, DedupeKey: stated.DedupeKey,
	}) == bus.KeptCopyUnanswered
}
