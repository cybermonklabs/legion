package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roles"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type requestOutcome string

const (
	outcomeAccepted                requestOutcome = "accepted"
	outcomeInvalidRequest          requestOutcome = "invalid_request"
	outcomeTooLarge                requestOutcome = "too_large"
	outcomeAuthRefused             requestOutcome = "auth_refused"
	outcomeAuthUnavailable         requestOutcome = "auth_unavailable"
	outcomeAuthRateLimited         requestOutcome = "auth_rate_limited"
	outcomePreHandlerResponse      requestOutcome = "pre_handler_response"
	outcomeStarting                requestOutcome = "starting"
	outcomeBusUnavailable          requestOutcome = "bus_unavailable"
	outcomeNoLiveSession           requestOutcome = "no_live_session"
	outcomeSessionStopped          requestOutcome = "session_stopped"
	outcomeCapabilityRefused       requestOutcome = "capability_refused"
	outcomeRoleUnclaimed           requestOutcome = "role_unclaimed"
	outcomeRoleLapsed              requestOutcome = "role_lapsed"
	outcomeRoleNoSourceSession     requestOutcome = "role_no_source_session"
	outcomeRoleClaimUnreadable     requestOutcome = "role_claim_unreadable"
	outcomePublishDenied           requestOutcome = "publish_denied"
	outcomeDeliveryFailed          requestOutcome = "delivery_failed"
	outcomeStreamFull              requestOutcome = "stream_full"
	outcomeStoredCopyUnreadable    requestOutcome = "stored_copy_unreadable"
	outcomeLateFrameUnsettled      requestOutcome = "forward_unsettled"
	outcomeForwardKeyConflict      requestOutcome = "forward_key_conflict"
	outcomeSenderRateLimited       requestOutcome = "sender_rate_limited"
	outcomeNotInProject            requestOutcome = "not_in_project"
	outcomeEarlierAttemptInProcess requestOutcome = "earlier_attempt_in_process"
	outcomeSubjectNotDeployed      requestOutcome = "subject_not_deployed"
	outcomeListenerStopping        requestOutcome = "listener_stopping"
	outcomeRoleMessageEnded        requestOutcome = "role_message_ended"
)

const (
	sendRoute    = "/v1/messages/send"
	publishRoute = "/v1/messages/publish"
)

type requestRecord struct {
	logger *logging.Logger

	line, route, requestID      string
	publicationID               string
	peer, credential, principal string
	laneKey, lane, role         string
	source, sourceSession       string
	logged                      bool
	item                        *contracts.Envelope
	held                        string
	holder                      string
	charge                      *senderCharge
	refused                     *senderRefusal
	legionKey                   legionKeyDecision
	finishedBodyRefused         *metrics.Counter
	roleSend                    eventline.RoleSend
	roleSendOwed                bool
}

func (rec *requestRecord) enterRoleSend(r *http.Request, dispatchPrincipal string, path eventline.RoleSendPath, role, sourceSession string) {
	class, caller := roleSendCaller(r, dispatchPrincipal, sourceSession)
	rec.roleSend, rec.roleSendOwed = eventline.NewRoleSend(path, role, class, caller), true
}

func (rec *requestRecord) writeRoleSend() {
	if rec.roleSendOwed {
		rec.roleSendOwed = false
		rec.roleSend.Write()
	}
}

func roleSendCaller(r *http.Request, dispatchPrincipal, sourceSession string) (eventline.CallerClass, string) {
	if caller, ok := brokerCaller(r); ok {
		if daemonCaller(r) {
			return eventline.CallerDaemon, caller.Session
		}
		return eventline.CallerSession, caller.Session
	}
	if r.Context().Value(passedKindKey{}) == native.RoleCallerDispatch {
		return eventline.CallerDispatch, string(eventline.CallerDispatch)
	}
	if principal := verifiedPrincipal(r); principal != "" {
		if principal == dispatchPrincipal {
			return eventline.CallerDispatch, principal
		}
		return eventline.CallerService, principal
	}
	if record := requestRecordOf(r); record != nil && record.credential == credentialSharedToken {
		return eventline.CallerSharedToken, sourceSession
	}
	return eventline.CallerOther, sourceSession
}

type requestRecordKey struct{}

func requestRecordOf(r *http.Request) *requestRecord {
	rec, _ := r.Context().Value(requestRecordKey{}).(*requestRecord)
	return rec
}

func (rec *requestRecord) start(r *http.Request, logger *logging.Logger, route string) {
	rec.logger, rec.route, rec.requestID, rec.peer = logger, route, id.New(), r.RemoteAddr
	if route == sendRoute {
		rec.line, rec.laneKey = "listener send", "target_session"
	} else {
		rec.line, rec.laneKey = "listener publish", "topic"
	}
}

func beginMessageRoute(w http.ResponseWriter, r *http.Request, logger *logging.Logger, route string) (*requestRecord, http.ResponseWriter) {
	if captured, ok := w.(*recordedResponse); ok {
		w = captured.ResponseWriter
	}
	rec := requestRecordOf(r)
	if rec == nil {
		rec = new(requestRecord)
		rec.start(r, logger, route)
	}
	return rec, w
}

func recordMessageRequests(logger *logging.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := r.URL.Path
		if (route != sendRoute && route != publishRoute) ||
			(r.URL.RawPath != "" && strings.Count(r.URL.EscapedPath(), "/") != strings.Count(route, "/")) {
			next.ServeHTTP(w, r)
			return
		}
		answer := &recordedResponse{ResponseWriter: w}
		rec := &answer.record
		rec.start(r, logger, route)
		next.ServeHTTP(answer, r.WithContext(context.WithValue(r.Context(), requestRecordKey{}, rec)))
		if rec.logged {
			return
		}
		status := answer.status
		if status == 0 {
			status = http.StatusOK
		}
		outcome := outcomePreHandlerResponse
		switch status {
		case http.StatusBadRequest, http.StatusUnsupportedMediaType, http.StatusMisdirectedRequest:
			outcome = outcomeInvalidRequest
		case http.StatusUnauthorized, http.StatusForbidden:
			outcome = outcomeAuthRefused
		case http.StatusServiceUnavailable:
			outcome = outcomeAuthUnavailable
		case http.StatusTooManyRequests:
			outcome = outcomeAuthRateLimited
		}
		rec.write(status, outcome)
	})
}

type recordedResponse struct {
	http.ResponseWriter
	record requestRecord
	status int
}

func (w *recordedResponse) WriteHeader(status int) {
	if w.status == 0 && status >= http.StatusOK {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *recordedResponse) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (rec *requestRecord) accept(w http.ResponseWriter, value interface{}) {
	rec.acceptWith(w, http.StatusOK, value)
}

func (rec *requestRecord) acceptWith(w http.ResponseWriter, status int, value interface{}) {
	writeJSON(w, status, value)
	rec.write(status, outcomeAccepted)
}

func (rec *requestRecord) refuse(w http.ResponseWriter, status int, outcome requestOutcome, message string, expected ...string) {
	writeJSONError(w, status, message, expected...)
	rec.write(status, outcome)
}

func (rec *requestRecord) refuseBody(w http.ResponseWriter, status int, message string) {
	outcome := outcomeInvalidRequest
	if status == http.StatusRequestEntityTooLarge {
		outcome = outcomeTooLarge
	}
	rec.refuse(w, status, outcome, message)
}

func (rec *requestRecord) refuseWith(w http.ResponseWriter, status int, outcome requestOutcome, body interface{}) {
	writeJSON(w, status, body)
	rec.write(status, outcome)
}

func (rec *requestRecord) refuseBusUnavailable(w http.ResponseWriter, err error) {
	var finished *finishedBodyLimitError
	if !rec.logged && errors.As(err, &finished) {
		rec.finishedBodyRefused.Inc()
	}
	status := writeBusUnavailable(w, err)
	outcome := outcomeBusUnavailable
	switch {
	case errors.Is(err, errLateFrameUnsettled):
		outcome = outcomeLateFrameUnsettled
	case errors.Is(err, errStoredCopyUnread):
		rec.write(status, outcomeStoredCopyUnreadable, slog.String("error", err.Error()))
		return
	case errors.Is(err, bus.ErrStreamFull):
		outcome = outcomeStreamFull
	case status == http.StatusRequestEntityTooLarge:
		outcome = outcomeTooLarge
	case status == http.StatusBadRequest:
		outcome = outcomeInvalidRequest
	case earlierAttemptInProcess(err):
		outcome = outcomeEarlierAttemptInProcess
	case status == http.StatusForbidden:
		outcome = outcomePublishDenied
	case errors.Is(err, errListenerStopping):
		outcome = outcomeListenerStopping
	case notSent(err):
		outcome = outcomeSubjectNotDeployed
	}
	rec.write(status, outcome)
}

func (rec *requestRecord) refuseRoleClaimUnreadable(w http.ResponseWriter, role string, err error) {
	rec.write(writeRoleClaimUnreadable(w, role, err), outcomeRoleClaimUnreadable)
}

func (rec *requestRecord) refuseRoleHolder(w http.ResponseWriter, role string, result roles.Resolution, held []string) {
	writeRoleHolderError(w, role, result, held)
	outcome := outcomeRoleUnclaimed
	if result.State == roles.Lapsed {
		outcome = outcomeRoleLapsed
	}
	rec.holder = result.Holder
	rec.write(http.StatusNotFound, outcome)
}

func (rec *requestRecord) refuseRoleNoSourceSession(w http.ResponseWriter, role string, result roles.Resolution, held []string) {
	code := ""
	if rec.handedOver() {
		code = listenerwire.CodeRoleNotKept
	}
	rec.refuseNothingKept(w, role, result, held, noSourceSessionNotKept, code)
}

func (rec *requestRecord) refuseRoleSendNoSourceSession(w http.ResponseWriter, role string, result roles.Resolution) {
	rec.refuseNothingKept(w, role, result, nil, noSourceSessionSendNotKept, listenerwire.CodeRoleNotKept)
}

func (rec *requestRecord) refuseNothingKept(w http.ResponseWriter, role string, result roles.Resolution, held []string, why, code string) {
	refusal := roleHolderRefusal(role, result, held)
	refusal.Error += why
	refusal.Code = code
	writeJSON(w, http.StatusNotFound, refusal)
	rec.holder = result.Holder
	rec.write(http.StatusNotFound, outcomeRoleNoSourceSession)
}

func (rec *requestRecord) refuseSenderRateLimited(w http.ResponseWriter, refusal *senderRefusal) {
	rec.refused = refusal
	w.Header().Set("Retry-After", strconv.Itoa(refusal.retryAfterSeconds))
	rec.refuseWith(w, http.StatusTooManyRequests, outcomeSenderRateLimited, refusal.answer())
}

func (rec *requestRecord) handedOver() bool { return rec.credential == credentialRolePass }

func (rec *requestRecord) write(status int, outcome requestOutcome, details ...slog.Attr) {
	rec.writeRoleSend()
	rec.logged = true
	eventID, source, sourceSession := rec.held, rec.source, rec.sourceSession
	if rec.item != nil {
		eventID, source, sourceSession = rec.item.EventID, rec.item.Source, rec.item.SourceSession
	}
	attrs := make([]slog.Attr, 0, 16+len(details))
	attrs = append(attrs,
		slog.String("request_id", rec.requestID),
		slog.String("route", rec.route),
		slog.String("credential", rec.credential),
		slog.String("principal", rec.principal),
		slog.String("peer", rec.peer),
		slog.String(rec.laneKey, rec.lane),
		slog.String("event_id", eventID),
		slog.String("source", source),
		slog.String("source_session", sourceSession),
		slog.String("outcome", string(outcome)),
		slog.Int("status", status))
	attrs = append(attrs, details...)
	if rec.laneKey == "target_session" {
		attrs = append(attrs, slog.String("role", rec.role))
	}
	if rec.legionKey.verdict != "" {
		attrs = append(attrs, slog.String("legion_key_policy", string(rec.legionKey.policy)), slog.String("legion_key_verdict", rec.legionKey.verdict))
	}
	if rec.publicationID != "" {
		attrs = append(attrs, slog.String("publication_id", rec.publicationID))
	}
	if rec.holder != "" {
		attrs = append(attrs, slog.String("holder", rec.holder))
	}
	sender := rec.charge.counted()
	if rec.refused != nil {
		sender = rec.refused.sender
	}
	if sender != "" {
		attrs = append(attrs, slog.String("sender", sender))
	}
	level := slog.LevelWarn
	if outcome == outcomeAccepted {
		level = slog.LevelInfo
	}
	rec.logger.LogEvent(level, rec.line, attrs...)
}
