// The listener's caller record and outcome vocabulary for inbound sends and publishes.

package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/listenerwire"
)

// requestOutcome is what became of one inbound send or publish, in the fixed vocabulary those two
// records are read with: an operator's log filter matches these strings, so a route gets one word
// per answer and never a second spelling of the same one.
type requestOutcome string

const (
	outcomeAccepted           requestOutcome = "accepted"
	outcomeInvalidRequest     requestOutcome = "invalid_request"
	outcomeTooLarge           requestOutcome = "too_large"
	outcomeAuthRefused        requestOutcome = "auth_refused"
	outcomeAuthUnavailable    requestOutcome = "auth_unavailable"
	outcomeAuthRateLimited    requestOutcome = "auth_rate_limited"
	outcomePreHandlerResponse requestOutcome = "pre_handler_response"
	outcomeStarting           requestOutcome = "starting"
	outcomeBusUnavailable     requestOutcome = "bus_unavailable"
	// outcomeNoLiveSession belongs to the send route alone: the session registry holds no entry
	// of the target within the gone horizon and the known-session store no record of it, so
	// nothing of it is live and nothing of it is known. outcomeSessionStopped is the 409 of a
	// connected_only request that no live session takes: a send whose target is stopped, or a
	// role publish or marked send that no live holder takes (roleSend.noHolder,
	// refuseConnectedRoleMiss, refuseConnectedRoleStopped). The sender asked to be told rather
	// than have its message wait, and nothing was stored or handed off.
	// outcomeCapabilityRefused is the send route's
	// target, or the publish route's role holder (sendToRole), that will not take this delivery
	// mode.
	outcomeNoLiveSession     requestOutcome = "no_live_session"
	outcomeSessionStopped    requestOutcome = "session_stopped"
	outcomeCapabilityRefused requestOutcome = "capability_refused"
	// outcomeRoleUnclaimed and outcomeRoleLapsed belong to the publish route alone. Both answer
	// 404 and neither is outcomeNoLiveSession: the request named a role, not a session, and the
	// two say different things about the claim behind it.
	outcomeRoleUnclaimed requestOutcome = "role_unclaimed"
	outcomeRoleLapsed    requestOutcome = "role_lapsed"
	// outcomeRoleNoSourceSession is a role send that names no source session, to a role with no
	// live holder, answered 404 with nothing kept, because a kept copy that expired would reach no
	// sender: a role publish (roleSend.noHolder) and a send Dispatch marks with its role
	// (handOffOrKeepRoleSend). It is neither of the two above, which a send with keep: false or a
	// keep that failed gets, so a log filter counts these refusals apart; the body's reason still
	// names the state the resolution found.
	outcomeRoleNoSourceSession requestOutcome = "role_no_source_session"
	// outcomeRoleClaimUnreadable is the publish route's role claim record that the bus answered
	// and no read can decode (store.ErrMalformedRoleClaim): a 500, not outcomeBusUnavailable,
	// since the bus did answer and retrying reads the same record.
	outcomeRoleClaimUnreadable requestOutcome = "role_claim_unreadable"
	// outcomePublishDenied is a publish the server refused under this listener's own publish
	// permissions (bus.ErrPublishDenied). Only refuseBusUnavailable records it, from the 403 that
	// writeBusUnavailable writes. It is not outcomeBusUnavailable: the bus answered, with a denial
	// no retry can get past.
	outcomePublishDenied requestOutcome = "publish_denied"
	// outcomeDeliveryFailed is the publish route's role send answered 504 (confirmed.go): its
	// window ended with no forward the stream stored for the holder.
	outcomeDeliveryFailed requestOutcome = "delivery_failed"
	// outcomeStreamFull is a send or publish the stream refused because it holds its byte limit
	// (bus.ErrStreamFull). It is not outcomeBusUnavailable: the bus answered, that the stream is
	// full, so an operator reading the record looks at the stream's size, not for an outage.
	outcomeStreamFull requestOutcome = "stream_full"
	// outcomeStoredCopyUnreadable is a send, a topic publish or a role send whose message id the
	// stream already knows, when the listener read no stored copy to answer (errStoredCopyUnread
	// names the cases): the 503 with Retry-After: 1 under storedCopyUnreadablePrefix, and not
	// outcomeBusUnavailable: the bus answered.
	outcomeStoredCopyUnreadable requestOutcome = "stored_copy_unreadable"
	// outcomeLateFrameUnsettled records the 503 maybe_stored for a late role forward
	// whose delivery the listener cannot confirm (errLateFrameUnsettled).
	outcomeLateFrameUnsettled requestOutcome = "forward_unsettled"
	outcomeForwardKeyConflict requestOutcome = "forward_key_conflict"
	// outcomeSenderRateLimited is a send or publish of an agent session whose count under the
	// operator's sender limit was empty (sender_limit.go), answered 429 before the route read a
	// session, resolved a role, reported a wake or stored anything, so no other record holds the
	// message. It is not outcomeAuthRateLimited, which is for checking a broker token rather
	// than sending a message.
	outcomeSenderRateLimited requestOutcome = "sender_rate_limited"
	// outcomeNotInProject belongs to the publish route of an edge listener alone: a topic that is
	// no role subject of the token's projects, refused 403 topic_not_published (project_scope.go,
	// edgePublishRefusal). A send to a session of another project is outcomeNoLiveSession, since
	// it is answered as one.
	outcomeNotInProject requestOutcome = "not_in_project"
	// outcomeEarlierAttemptInProcess is a send, a topic publish or a role send whose request
	// ended while the stream was still storing an earlier publish or forward under the same
	// message id (errEarlierAttemptInProcess), answered 503 maybe_stored. It is not
	// outcomeBusUnavailable, nor a role send's outcomeDeliveryFailed: the bus answered, that the
	// earlier attempt is in process, and the stream may store it yet.
	outcomeEarlierAttemptInProcess requestOutcome = "earlier_attempt_in_process"
	// outcomeSubjectNotDeployed is a send or publish whose message the bus refused before it sent
	// anything, because the deployed stream does not capture a topic this build stores
	// (bus.ErrSubjectNotDeployed, notSent), answered 503 under notSentPrefix. It is not
	// outcomeBusUnavailable: the bus was never asked, so an operator reading the record looks at the
	// stream's subjects, a hub move's quiesce or an edit of them, not for an outage.
	outcomeSubjectNotDeployed requestOutcome = "subject_not_deployed"
)

const (
	sendRoute    = "/v1/messages/send"
	publishRoute = "/v1/messages/publish"
)

// requestRecord starts before the startup and auth gates. The route adds decoded metadata and
// records its business outcome when it answers. The record never carries the payload or token.
type requestRecord struct {
	logger *logging.Logger

	line, route, requestID      string
	peer, credential, principal string
	laneKey, lane, role         string
	source, sourceSession       string
	logged                      bool
	// item supplies metadata until a stored copy replaces it (answerStored). Then held is the
	// stored event ID and source and sourceSession still name the requesting sender.
	item   *contracts.Envelope
	held   string
	holder string
	// charge is the message's take from its sender's count (senderLimit.admit), nil for a message
	// the limit does not count, and refused the refusal of a message whose count was empty. The
	// line names the sender of a refusal, and of a charge only once it costs one
	// (senderCharge.counted), so the field sender marks exactly the messages that cost one or were
	// refused for the rate, and no other line of the listener carries it.
	charge  *senderCharge
	refused *senderRefusal
	// roleSend is the line of the role send this request is, from the moment the publish route
	// read a role's topic (enterRoleSend) until it is written, once, where the send entered: the
	// role path (sendToRole), or the route's refusal before it (write). roleSendOwed says it is
	// still to write.
	roleSend     eventline.RoleSend
	roleSendOwed bool
}

// enterRoleSend makes this request the role send to role on path by r's caller (roleSendCaller),
// whose line is owed until writeRoleSend.
func (rec *requestRecord) enterRoleSend(r *http.Request, dispatchPrincipal string, path eventline.RoleSendPath, role, sourceSession string) {
	class, caller := roleSendCaller(r, dispatchPrincipal, sourceSession)
	rec.roleSend, rec.roleSendOwed = eventline.NewRoleSend(path, role, class, caller), true
}

// writeRoleSend writes the role send's line where one is owed, once.
func (rec *requestRecord) writeRoleSend() {
	if rec.roleSendOwed {
		rec.roleSendOwed = false
		rec.roleSend.Write()
	}
}

// roleSendCaller is the class and the caller of a role send r makes, as its credential proves
// them: a Legion daemon's own broker token (daemonCaller) and any other broker token name their
// session; a verified principal names itself, Dispatch's (dispatchPrincipal) as dispatch and any
// other as a service. The shared token and every other credential prove no caller, so the caller
// is sourceSession, the envelope's own unverified word for its sender.
func roleSendCaller(r *http.Request, dispatchPrincipal, sourceSession string) (eventline.CallerClass, string) {
	if caller, ok := brokerCaller(r); ok {
		if daemonCaller(r) {
			return eventline.CallerDaemon, caller.Session
		}
		return eventline.CallerSession, caller.Session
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

// Keep the native writer for the body reader: http.MaxBytesReader uses a private net/http
// interface to tell the server not to reuse a connection whose body exceeds the limit.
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

// recordMessageRequests sees answers before the route is reached without reading the body.
func recordMessageRequests(logger *logging.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := r.URL.Path
		// ServeMux splits the escaped path before decoding each segment. A decoded
		// route with an escaped slash is not the same route.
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
			status = http.StatusOK // net/http's implicit answer on return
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

// The startup, auth and mux answers set their status before writing. Only observe
// headers here. The native writer sends every body.
func (w *recordedResponse) WriteHeader(status int) {
	if w.status == 0 && status >= http.StatusOK {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *recordedResponse) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// accept writes the handler's 200 and records the request as accepted.
func (rec *requestRecord) accept(w http.ResponseWriter, value interface{}) {
	rec.acceptWith(w, http.StatusOK, value)
}

// acceptWith writes an accepted answer under a status of its own and records it as accepted: the
// publish route's 202 for a role message it kept rather than delivered (roleSend.kept), which is
// an answer and not a refusal, and is a different fact from the 200 of a message a holder took.
func (rec *requestRecord) acceptWith(w http.ResponseWriter, status int, value interface{}) {
	writeJSON(w, status, value)
	rec.write(status, outcomeAccepted)
}

// refuse writes exactly the named refusal writeJSONError writes, and records it under outcome.
func (rec *requestRecord) refuse(w http.ResponseWriter, status int, outcome requestOutcome, message string, expected ...string) {
	writeJSONError(w, status, message, expected...)
	rec.write(status, outcome)
}

// refuseBody answers a body the route could not read (readAPIBody) and records it: too_large for a
// body past apiBodyLimit, and invalid_request for a body that is not JSON.
func (rec *requestRecord) refuseBody(w http.ResponseWriter, status int, message string) {
	outcome := outcomeInvalidRequest
	if status == http.StatusRequestEntityTooLarge {
		outcome = outcomeTooLarge
	}
	rec.refuse(w, status, outcome, message)
}

// refuseWith writes a refusal whose body says more than writeJSONError's - a confirmed send's 403
// naming the holder or its 504 naming who did not confirm (confirmed.go) - and records it under
// outcome.
func (rec *requestRecord) refuseWith(w http.ResponseWriter, status int, outcome requestOutcome, body interface{}) {
	writeJSON(w, status, body)
	rec.write(status, outcome)
}

// refuseBusUnavailable answers a bus that did not serve the request and records the outcome the
// status it wrote implies: 413 is the caller's own oversized message, 400 the subject or key NATS
// will not take however often it is sent, 403 the publish this listener's own grant denies, and
// anything else the bus not answering. The status is read back from the write rather than
// classified a second time here, so the pair cannot drift, with five exceptions that share their
// 503 with the bus not answering, so the error tells them apart: a full stream (bus.ErrStreamFull),
// a stored copy that could not be read back (errStoredCopyUnread), a late frame whose withdrawal
// could not be settled (errLateFrameUnsettled), a request that ended while an earlier publish
// under its message id was still in process (earlierAttemptInProcess), and a message the bus
// refused before it sent anything (notSent).
func (rec *requestRecord) refuseBusUnavailable(w http.ResponseWriter, err error) {
	status := writeBusUnavailable(w, err)
	outcome := outcomeBusUnavailable
	switch {
	case errors.Is(err, errLateFrameUnsettled):
		outcome = outcomeLateFrameUnsettled
	case errors.Is(err, errStoredCopyUnread):
		outcome = outcomeStoredCopyUnreadable
	case errors.Is(err, bus.ErrStreamFull):
		outcome = outcomeStreamFull
	case status == http.StatusRequestEntityTooLarge:
		outcome = outcomeTooLarge
	case status == http.StatusBadRequest:
		outcome = outcomeInvalidRequest
	case status == http.StatusForbidden:
		outcome = outcomePublishDenied
	case earlierAttemptInProcess(err):
		outcome = outcomeEarlierAttemptInProcess
	case notSent(err):
		outcome = outcomeSubjectNotDeployed
	}
	rec.write(status, outcome)
}

// refuseRoleClaimUnreadable answers a publish whose role claim record cannot be decoded
// (store.ErrMalformedRoleClaim) with the 500 writeRoleClaimUnreadable writes for both routes that
// resolve a role, and records it under its own outcome rather than bus_unavailable: the bus
// answered, so naming it bus_unavailable would send an operator after an outage that never
// happened instead of after the record.
func (rec *requestRecord) refuseRoleClaimUnreadable(w http.ResponseWriter, role string, err error) {
	rec.write(writeRoleClaimUnreadable(w, role, err), outcomeRoleClaimUnreadable)
}

// refuseRoleHolder answers the publish route's two role-holder refusals. A lapsed holder is the
// session the claim named, which the answer's own body names as well, so the record carries it;
// an unclaimed role has no holder to carry.
func (rec *requestRecord) refuseRoleHolder(w http.ResponseWriter, role string, result roles.Resolution) {
	writeRoleHolderError(w, role, result)
	outcome := outcomeRoleUnclaimed
	if result.State == roles.Lapsed {
		outcome = outcomeRoleLapsed
	}
	rec.holder = result.Holder
	rec.write(http.StatusNotFound, outcome)
}

// refuseRoleNoSourceSession answers a role publish whose keep would tell nobody
// (roleSend.keepTellsNobody: it names no source session, delivers no Dispatch post and is no
// keep time under Dispatch's source; a Legion daemon's keep time that names no session among them),
// to a role with no live holder while ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION is
// unset, with the 404 refuseRoleHolder writes (roleHolderRefusal), whose error also says that
// nothing was kept and why (noSourceSessionNotKept), and records it under
// outcomeRoleNoSourceSession, carrying a lapsed holder as refuseRoleHolder does.
func (rec *requestRecord) refuseRoleNoSourceSession(w http.ResponseWriter, role string, result roles.Resolution) {
	rec.refuseNothingKept(w, role, result, noSourceSessionNotKept, "")
}

// refuseRoleSendNoSourceSession answers a send Dispatch marks with its role that names no source
// session, to a role with no live holder that no daemon took (handOffOrKeepRoleSend), as
// refuseRoleNoSourceSession answers such a publish, its error saying the send, not the publish,
// names none (noSourceSessionSendNotKept), and its code saying so to a program
// (listenerwire.CodeRoleNotKept), which Dispatch sends the attempt again on.
func (rec *requestRecord) refuseRoleSendNoSourceSession(w http.ResponseWriter, role string, result roles.Resolution) {
	rec.refuseNothingKept(w, role, result, noSourceSessionSendNotKept, listenerwire.CodeRoleNotKept)
}

// refuseNothingKept writes the 404 of a role whose claim has no live holder (roleHolderRefusal)
// with why after its error and code as its code, recorded outcomeRoleNoSourceSession, carrying a
// lapsed holder.
func (rec *requestRecord) refuseNothingKept(w http.ResponseWriter, role string, result roles.Resolution, why, code string) {
	refusal := roleHolderRefusal(role, result)
	refusal.Error += why
	refusal.Code = code
	writeJSON(w, http.StatusNotFound, refusal)
	rec.holder = result.Holder
	rec.write(http.StatusNotFound, outcomeRoleNoSourceSession)
}

// refuseSenderRateLimited answers a message whose sender's count was empty (senderLimit.take)
// with the 429: Retry-After and the body's retry_after_seconds name the same whole seconds,
// until the count holds one message again. It records the request under outcomeSenderRateLimited
// with the sender the limit refused.
func (rec *requestRecord) refuseSenderRateLimited(w http.ResponseWriter, refusal *senderRefusal) {
	rec.refused = refusal
	w.Header().Set("Retry-After", strconv.Itoa(refusal.retryAfterSeconds))
	rec.refuseWith(w, http.StatusTooManyRequests, outcomeSenderRateLimited, refusal.answer())
}

// write emits the one line, INFO for a request this listener took and WARN for one it refused.
// A repeat records the stored copy's event_id but names the sender who made this request. A role
// send's line still owed, one the route refused before its role path, is written first.
func (rec *requestRecord) write(status int, outcome requestOutcome) {
	rec.writeRoleSend()
	rec.logged = true
	eventID, source, sourceSession := rec.held, rec.source, rec.sourceSession
	if rec.item != nil {
		eventID, source, sourceSession = rec.item.EventID, rec.item.Source, rec.item.SourceSession
	}
	attrs := make([]slog.Attr, 0, 14)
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
	if rec.laneKey == "target_session" {
		attrs = append(attrs, slog.String("role", rec.role))
	}
	if rec.holder != "" {
		attrs = append(attrs, slog.String("holder", rec.holder))
	}
	// The charge is read as the line is written, which is why every route marks it before it
	// answers (senderCharge).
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
