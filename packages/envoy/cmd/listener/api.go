package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/refusal"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

type streamInfoLookup interface {
	StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error)
}

func refuseWithoutList(w http.ResponseWriter, record *requestRecord) {
	refusal := privateProjectsUnknownRefusal()
	w.Header().Set("Retry-After", strconv.Itoa(refusal.retryAfter))
	record.refuseWith(w, refusal.status, outcomeNotInProject, refusal.body)
}

func optedOutOfHandoff(body listenerwire.MessageBody) bool {
	return body.Handoff != nil && !*body.Handoff
}

func noLiveSession(ctx context.Context, sessions *session.SessionRegistry, hold *privateHold, sessionID string, entry session.SessionEntry, state session.State) listenerwire.NoLiveSessionRefusal {
	refusal := listenerwire.NoLiveSessionRefusal{
		Error:    contracts.NoLiveSession + " " + sessionID,
		State:    state,
		LastSeen: lastSeenOf(ctx, sessions, hold, sessionID, entry),
	}
	if refusal.LastSeen == 0 {
		refusal.Error += "; this listener does not know when it last registered"
	}
	return refusal
}

func lastSeenOf(ctx context.Context, sessions *session.SessionRegistry, hold *privateHold, sessionID string, entry session.SessionEntry) int64 {
	if !answersFromEntry(entry) {
		entry = sessions.LastSeenEntry(ctx, sessionID)
	}
	return hold.shownHeartbeat(sessionID, entry)
}

type roleSetResponse struct {
	store.Interest
	HolderEpoch uint64   `json:"holder_epoch,omitempty"`
	Warnings    []string `json:"warnings,omitempty"`
}

const unwiredRepositoryWarningTimeout = 750 * time.Millisecond

func writeJSON(w http.ResponseWriter, status int, value interface{}) {
	if status == http.StatusServiceUnavailable && !refusalCodesChecked(w) {
		requireRefusalCode(value)
	}
	encodeJSON(w, status, value)
}

func encodeJSON(w http.ResponseWriter, status int, value interface{}) {
	noteRegistrationAnswer(w, value)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeToldAnswer(w http.ResponseWriter, r *http.Request, answer listenerwire.SubscribeResponse, sent func(gap bool), told func()) {
	body, err := json.Marshal(answer)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("encode the registration's answer: %v", err))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	if _, err := w.Write(body); err != nil {
		return
	}
	gap := answer.Delivery != nil && answer.Delivery.Gap != nil && *answer.Delivery.Gap
	if gap || told != nil {
		if err := http.NewResponseController(w).Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return
		}
		recordRegistrationAnswer(w)
	}
	sent(gap)
	if told != nil && r.Context().Err() == nil {
		told()
	}
}

func writeJSONError(w http.ResponseWriter, status int, message string, expected ...string) {
	writeJSON(w, status, listenerwire.APIError{Error: message, Expected: expected})
}

func writeOutage(w http.ResponseWriter, code, message string) {
	writeJSON(w, http.StatusServiceUnavailable, listenerwire.APIError{Code: code, Error: message})
}

func writeRoleClaimNotWritten(w http.ResponseWriter, message string) {
	w.Header().Set("Retry-After", "1")
	writeJSON(w, http.StatusServiceUnavailable, listenerwire.APIError{Error: message, Code: listenerwire.CodeRoleClaimNotWritten})
}

const (
	listRefillingMessage    = "envoy: the agent list is refilling; try again in a moment"
	listRefillingRetryAfter = "5"
)

func writeListRefilling(w http.ResponseWriter) {
	w.Header().Set("Retry-After", listRefillingRetryAfter)
	writeJSON(w, http.StatusServiceUnavailable, listenerwire.APIError{Error: listRefillingMessage, Code: listenerwire.CodeRefilling})
}

// writeNATSError answers err, a failure of the bus or one of its buckets, with status and message
// and, where the answer is a 503, code. A refused or too large write is the client's 400 or 413,
// with no code. A write that gave up because the record changed under every attempt is a 503
// store_conflict, whose error keeps the words of a bus that did not answer, which deployed clients
// read.
func writeNATSError(w http.ResponseWriter, err error, status int, message, code string) int {
	switch {
	case errors.Is(err, bus.ErrTooLarge):
		status, message, code = http.StatusRequestEntityTooLarge, err.Error(), ""
	case errors.Is(err, bus.ErrRefused):
		status, message, code = http.StatusBadRequest, err.Error(), ""
	case errors.Is(err, session.ErrWriteConflict), errors.Is(err, store.ErrInterestTopicsNotMerged),
		errors.Is(err, store.ErrInterestTopicsNotRemoved), errors.Is(err, store.ErrInterestPlanConflict):
		w.Header().Set("Retry-After", "1")
		status, code = http.StatusServiceUnavailable, listenerwire.CodeStoreConflict
		if !strings.HasPrefix(message, busUnansweredPrefix) {
			message = fmt.Sprintf("%s: %s", busUnansweredPrefix, err)
		}
	}
	writeJSON(w, status, listenerwire.APIError{Code: code, Error: message})
	return status
}

const busUnansweredPrefix = contracts.BusUnansweredPrefix

const streamFullPrefix = "envoy: the message bus refused the message because its stream is full"

const storedCopyUnreadablePrefix = "envoy: the stream already knows this message's id, and no stored copy of it was read"

const lateFrameUnsettledPrefix = "envoy: delivery of the late role forward could not be confirmed"

const earlierAttemptInProcessPrefix = "envoy: an earlier attempt of this message is still being stored"

const notSentPrefix = contracts.MessageNotSentPrefix

const grantGuardPrefix = "envoy: the role grant guard refused the claim because this listener cannot vouch that its holder stopped renewing it"

func writeBusUnavailable(w http.ResponseWriter, err error) int {
	if away, ok := awayOf(err); ok && !mayHaveStored(err) && !earlierAttemptInProcess(err) {
		return writeRoleAway(w, away, roleActSend)
	}
	switch {
	case errors.Is(err, errLateFrameUnsettled):
		reason := strings.TrimPrefix(err.Error(), errLateFrameUnsettled.Error()+": ")
		return writeRetryableStoredError(w, fmt.Sprintf("%s: %s", lateFrameUnsettledPrefix, reason), listenerwire.CodeMaybeStored)
	case errors.Is(err, errStoredCopyUnread):
		code := listenerwire.CodeStoredCopyUnread
		if leavesStoreUnsettled(err) {
			code = listenerwire.CodeMaybeStored
		}
		return writeRetryableStoredError(w, storedCopyUnreadablePrefix+": try the same request again", code)
	}
	inProcess, lookupFailed := earlierAttemptInProcess(err), errors.Is(err, errKeyedLookupFailed)
	stored, full := mayHaveStored(err) && !lookupFailed, errors.Is(err, bus.ErrStreamFull)
	if errors.Is(err, bus.ErrPublishDenied) && !stored && !inProcess {
		writeJSONError(w, http.StatusForbidden, fmt.Sprintf("%s: %s", listenerwire.PublishDeniedPrefix, err))
		return http.StatusForbidden
	}
	prefix, code := busUnansweredPrefix, listenerwire.CodeBusUnanswered
	switch {
	case full:
		prefix, code = streamFullPrefix, listenerwire.CodeStreamFull
	case inProcess:
		prefix = earlierAttemptInProcessPrefix
	case lookupFailed || notSent(err):
		prefix, code = notSentPrefix, listenerwire.CodeNotSent
		if errors.Is(err, errListenerStopping) {
			code = listenerwire.CodeListenerStopping
		}
	case errors.Is(err, store.ErrRoleViewNotReady):
		code = listenerwire.CodeRoleViewNotReady
	case errors.Is(err, session.ErrMalformedKnownSession), errors.Is(err, errMalformedSessionList):
		code = listenerwire.CodeMalformedRecord
	}
	if stored || inProcess {
		code = listenerwire.CodeMaybeStored
	}
	if !stored && !full && !inProcess {
		if !errors.Is(err, bus.ErrRefused) {
			w.Header().Set("Retry-After", "1")
		}
		return writeNATSError(w, err, http.StatusServiceUnavailable, fmt.Sprintf("%s: %s", prefix, err), code)
	}
	w.Header().Set("Retry-After", "1")
	writeOutage(w, code, fmt.Sprintf("%s: %s", prefix, err))
	return http.StatusServiceUnavailable
}

func writeRetryableStoredError(w http.ResponseWriter, message, code string) int {
	w.Header().Set("Retry-After", "1")
	writeOutage(w, code, message)
	return http.StatusServiceUnavailable
}

func mayHaveStored(err error) bool {
	return errors.Is(err, bus.ErrUnacknowledged)
}

func notSent(err error) bool {
	return (errors.Is(err, bus.ErrSubjectNotDeployed) || errors.Is(err, errListenerStopping)) && !mayHaveStored(err)
}

func writeGrantGuardRefusal(w http.ResponseWriter, role, holder string, holderEpoch uint64, err error) {
	answer := map[string]any{
		"error":  fmt.Sprintf("%s: %s", grantGuardPrefix, err),
		"role":   role,
		"holder": holder,
	}
	withHolderEpoch(answer, holderEpoch)
	writeJSON(w, http.StatusConflict, answer)
}

func withHolderEpoch(answer map[string]any, epoch uint64) {
	if epoch != 0 {
		answer["holder_epoch"] = epoch
	}
}

func storeAnswered(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	return storeAnswer(err)
}

var joinedType = reflect.TypeOf(errors.Join(errors.New("")))

func storeAnswer(err error) bool {
	for e := err; e != nil; e = errors.Unwrap(e) {
		if joined, ok := e.(interface{ Unwrap() []error }); ok && reflect.TypeOf(e) == joinedType {
			for _, part := range joined.Unwrap() {
				if !storeAnswer(part) {
					return false
				}
			}
			return true
		}
	}
	return errors.Is(err, bus.ErrRefused) || errors.Is(err, nats.ErrKeyNotFound) || bus.IsCASConflict(err) ||
		errors.Is(err, store.ErrMalformedInterest) || errors.Is(err, store.ErrMalformedRoleClaim) ||
		errors.Is(err, session.ErrWriteConflict) || errors.Is(err, store.ErrInterestTopicsNotMerged) ||
		errors.Is(err, store.ErrInterestTopicsNotRemoved)
}

func writeStoreError(ctx context.Context, w http.ResponseWriter, err error, status int) {
	if _, ok := writeRoleActRefused(w, err, roleActOther); ok {
		return
	}
	if storeAnswered(ctx, err) {
		code := ""
		if status == http.StatusServiceUnavailable {
			code = storeAnswerCode(err)
		}
		writeNATSError(w, err, status, err.Error(), code)
		return
	}
	writeBusUnavailable(w, err)
}

func storeAnswerCode(err error) string {
	if errors.Is(err, store.ErrMalformedInterest) || errors.Is(err, store.ErrMalformedRoleClaim) {
		return listenerwire.CodeMalformedRecord
	}
	return listenerwire.CodeStoreConflict
}

func validateMessageBody(body listenerwire.MessageBody) (string, string, listenerwire.ExpectsReply) {
	for _, field := range []struct {
		name  string
		value *string
	}{
		{"in_reply_to", body.InReplyTo},
		{"supersedes", body.Supersedes},
	} {
		if field.value != nil && strings.TrimSpace(*field.value) == "" {
			return field.name + " must not be empty", field.name, listenerwire.ExpectsReplyUnset
		}
	}
	if refusal := blankSenderRefusal(body.SourceSession); refusal != "" {
		return refusal, "source_session", listenerwire.ExpectsReplyUnset
	}
	if body.Urgency != nil {
		if *body.Urgency == "" || (*body.Urgency != "low" && *body.Urgency != "med" && *body.Urgency != "high" && *body.Urgency != "blocking") {
			return "urgency must be one of low, med, high, blocking", "urgency", listenerwire.ExpectsReplyUnset
		}
	}
	expectsReply, err := listenerwire.ParseExpectsReply(body.ExpectsReply)
	if err != nil {
		return "expects_reply must be one of " + listenerwire.ExpectsReplyVocabulary, "expects_reply", listenerwire.ExpectsReplyUnset
	}
	return "", "", expectsReply
}

func blankSenderRefusal(sourceSession string) string {
	if sourceSession != "" && strings.TrimSpace(sourceSession) == "" {
		return "source_session must not be blank"
	}
	return ""
}

func optionalString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func listenerMessage(body listenerwire.MessageBody, expectsReply contracts.ExpectsReply) contracts.Message {
	return contracts.Message{
		Source:        body.Source,
		SourceSession: body.SourceSession,
		Text:          body.Message,
		Payload:       body.Payload,
		InReplyTo:     optionalString(body.InReplyTo),
		Supersedes:    optionalString(body.Supersedes),
		Urgency:       optionalString(body.Urgency),
		ExpectsReply:  expectsReply,
		ExpiresAt:     body.ExpiresAt,
	}
}

func expectsReplyAnswer(requested json.RawMessage, answered contracts.ExpectsReply) json.RawMessage {
	if answered == contracts.ExpectsReplyUnset {
		return nil
	}
	if spoken, err := listenerwire.ParseExpectsReply(requested); err == nil && spoken == answered {
		return requested
	}
	written, err := json.Marshal(answered)
	if err != nil {
		return nil
	}
	return written
}

func (p *privateProjects) storageHold(readers []string) *privateHold {
	if p == nil {
		return nil
	}
	return &privateHold{allowed: readers, source: p}
}

func (p *privateProjects) directReaders(recipient session.SessionEntry) []string {
	if p == nil {
		return nil
	}
	return mailScope(recipient, p.now()).receives
}

type forwardVerdictKind uint8

const (
	forwardAllowed forwardVerdictKind = iota
	forwardEcho
	forwardRepeat
	forwardModeUnreadable
	forwardModeUnadvertised
)

type forwardVerdict struct {
	kind    forwardVerdictKind
	mode    string
	refusal string
}

func beforeForward(item contracts.Envelope, holder string, entry session.SessionEntry, seen func(key bus.MsgKey, sessionID string) bool) forwardVerdict {
	if item.SourceSession != "" && item.SourceSession == holder {
		return forwardVerdict{kind: forwardEcho}
	}
	if seen != nil && seen(bus.MsgIDKey(item), holder) {
		return forwardVerdict{kind: forwardRepeat}
	}
	return deliveryModeVerdict(holder, entry, item.Payload)
}

func deliveryModeVerdict(sessionID string, entry session.SessionEntry, payload string) forwardVerdict {
	return deliveryModeVerdictFor(sessionID, entry.Capabilities, true, payload)
}

func recordDeliveryModeVerdict(sessionID string, record session.KnownSession, payload string) forwardVerdict {
	return deliveryModeVerdictFor(sessionID, record.Capabilities, len(record.Capabilities) > 0, payload)
}

func deliveryModeVerdictFor(sessionID string, capabilities []string, advertised bool, payload string) forwardVerdict {
	mode, err := native.DeliveryMode(payload)
	switch {
	case err != nil:
		return forwardVerdict{
			kind:    forwardModeUnreadable,
			refusal: fmt.Sprintf("session %s sent a delivery mode that cannot be read unambiguously", sessionID),
		}
	case advertised && mode != "" && !slices.Contains(capabilities, mode):
		return forwardVerdict{
			kind:    forwardModeUnadvertised,
			mode:    mode,
			refusal: fmt.Sprintf("session %s does not advertise %s", sessionID, mode),
		}
	}
	return forwardVerdict{kind: forwardAllowed}
}

const sendRequestBudget = contracts.ListenerCallTimeout * 7 / 10

var sendRequestBudgetBuild string

var listenerSendRequestBudget = listenerBuildDuration("sendRequestBudgetBuild", sendRequestBudgetBuild, sendRequestBudget)

func sendRequestBound(bound time.Duration) time.Duration {
	return boundScaledTo(bound, listenerSendRequestBudget)
}

func boundScaledTo(bound, budget time.Duration) time.Duration {
	if budget == sendRequestBudget {
		return bound
	}
	return max(time.Nanosecond, time.Duration(float64(bound)*float64(budget)/float64(sendRequestBudget)))
}

func listenerRequestWaitOptions() []bus.ConnectOption {
	if listenerSendRequestBudget <= sendRequestBudget {
		return nil
	}
	return []bus.ConnectOption{bus.WithRequestWait(sendRequestBound(bus.RequestTimeout))}
}

const sendSessionReadTimeout = 1 * time.Second

const senderStampReadTimeout = 1 * time.Second

func (d *listenerDeps) firstCopyTooLarge(item contracts.Envelope, msgID string) error {
	return d.tooLargeToPublish(item, msgID, func(item contracts.Envelope, msgID string) error {
		return d.client.FirstCopyTooLarge(item, msgID, bus.Keep{})
	})
}

func refuseTooLargeToPublish(w http.ResponseWriter, d *listenerDeps, record *requestRecord, item contracts.Envelope, msgID string) bool {
	err := d.firstCopyTooLarge(item, msgID)
	if err == nil {
		return false
	}
	record.refuseBusUnavailable(w, err)
	return true
}

const (
	controllerDeliveryField    = "controller_delivery"
	searchSendRoute            = "/v1/messages/send/search-v1"
	searchSendCapabilityHeader = "Envoy-Search-Send"
)

type sendClassAsk struct {
	controllerDelivery string
	searchIntake       bool
	guardAutomatic     bool
	deliberate         bool
}

type sendClass struct {
	searchIntake, automatic, guarded bool
}

func (d *listenerDeps) classifySend(item *contracts.Envelope, msgID string, asked sendClassAsk) (sendClass, error) {
	measured := item.ControllerDelivery
	switch item.Source {
	case "dispatch":
		if err := classifyDispatchSend(item, asked); err != nil {
			return sendClass{}, err
		}
	default:
		if asked.controllerDelivery != "" || asked.searchIntake || asked.guardAutomatic {
			return sendClass{}, &errSendRefused{status: http.StatusForbidden, outcome: outcomeCapabilityRefused,
				text: "controller_delivery and automatic delivery options require the authenticated Dispatch source", fields: []string{controllerDeliveryField}}
		}
		if asked.deliberate {
			item.ControllerDelivery = contracts.ControllerDeliveryDeliberate
		}
	}
	class := sendClass{searchIntake: item.ControllerDelivery == contracts.ControllerDeliverySearch}
	class.automatic = class.searchIntake || item.ControllerDelivery == contracts.ControllerDeliveryRoutine
	legacySearch := asked.searchIntake && asked.controllerDelivery == ""
	class.guarded = class.automatic && (asked.guardAutomatic || legacySearch ||
		(d.delivery != nil && d.delivery.controllerDeliveryGate))
	if class.automatic && !class.guarded && item.Role == "" {
		return sendClass{}, &errSendRefused{status: http.StatusServiceUnavailable, outcome: outcomeBusUnavailable,
			code: listenerwire.CodeControllerDeliveryUnavailable,
			text: fmt.Sprintf("controller delivery authority is unavailable for %s Dispatch event %q to %q",
				item.ControllerDelivery, item.EventID, item.Topic)}
	}
	if item.ControllerDelivery != measured {
		if err := d.firstCopyTooLarge(*item, msgID); err != nil {
			return sendClass{}, err
		}
	}
	return class, nil
}

func classifyDispatchSend(item *contracts.Envelope, asked sendClassAsk) error {
	item.ControllerDelivery = asked.controllerDelivery
	if asked.searchIntake {
		switch item.ControllerDelivery {
		case "":
			item.ControllerDelivery = contracts.ControllerDeliverySearch
		case contracts.ControllerDeliverySearch:
		default:
			err := bus.ControllerDeliveryClassError(item.Topic, *item)
			return &errSendRefused{status: http.StatusBadRequest, outcome: outcomeInvalidRequest,
				text: err.Error() + "; search_intake=true requires search", fields: []string{controllerDeliveryField}}
		}
	}
	if err := classlessDispatchRefusal(*item); err != nil {
		return err
	}
	if !contracts.IsDispatchDeliveryClass(item.ControllerDelivery) ||
		(item.ControllerDelivery == contracts.ControllerDeliverySearch && item.Role != "") ||
		(item.ControllerDelivery == contracts.ControllerDeliveryDeliberate && asked.guardAutomatic) {
		err := bus.ControllerDeliveryClassError(item.Topic, *item)
		return &errSendRefused{status: http.StatusBadRequest, outcome: outcomeInvalidRequest, text: err.Error(), fields: []string{controllerDeliveryField}}
	}
	return nil
}

func classlessDispatchRefusal(item contracts.Envelope) error {
	if item.ControllerDelivery != "" {
		return nil
	}
	err := bus.ControllerDeliveryClassError(item.Topic, item)
	return &errSendRefused{status: http.StatusServiceUnavailable, outcome: outcomeBusUnavailable, text: err.Error(),
		fields: []string{controllerDeliveryField}, code: listenerwire.CodeControllerDeliveryClassRequired, retryAfter: true}
}

func refuseClasslessDispatch(w http.ResponseWriter, record *requestRecord, item contracts.Envelope) bool {
	err := classlessDispatchRefusal(item)
	if err == nil {
		return false
	}
	record.refuseSend(w, err)
	return true
}

func (d *listenerDeps) deliberateSessionSend(r *http.Request, record *requestRecord, item contracts.Envelope) bool {
	if item.Source != "agent" && item.Source != "human" {
		return false
	}
	if caller, ok := brokerCaller(r); ok {
		return caller.Session != "" && !daemonCaller(r)
	}
	if principal := verifiedPrincipal(r); principal != "" {
		return d.dispatchFieldRefusal(r, "source") != ""
	}
	return record.credential == credentialSharedToken
}

func sendHandler(d *listenerDeps, logger *logging.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r = authorizeMailRequest(r, d)
		record, w := beginMessageRoute(w, r, logger, sendRoute)
		searchRoute := r.URL.Path == searchSendRoute
		if searchRoute {
			w.Header().Set(searchSendCapabilityHeader, "1")
		}
		record.finishedBodyRefused = d.finishedBodyRefused
		if r.Method != http.MethodPost {
			record.refuse(w, http.StatusMethodNotAllowed, outcomeInvalidRequest, "method not allowed")
			return
		}
		arrived := d.clk().Now()
		ctx, cancel := clock.WithShownTimeout(d.clk(), r.Context(), listenerSendRequestBudget)
		defer cancel()
		var body listenerwire.MessageBody
		var targetSession string
		var request listenerwire.SendRequest
		if status, message := readAPIBody(w, r, &request); status != 0 {
			record.refuseBody(w, status, message)
			return
		}
		body = request.MessageBody
		if searchRoute && (body.Source != "dispatch" || request.ControllerDelivery != contracts.ControllerDeliverySearch || !request.SearchIntake) {
			record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest, "the Search send route requires source dispatch, controller_delivery search, and search_intake true",
				"source", controllerDeliveryField, "search_intake")
			return
		}
		targetSession = strings.TrimSpace(request.TargetSession)
		record.lane = targetSession
		record.role = request.Role
		record.source, record.sourceSession = body.Source, body.SourceSession
		if refusal := projectRefusal(r, d.dispatchPrincipal, request); refusal != "" {
			record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest, refusal, projectField)
			return
		}
		if contracts.TakeoverTarget(targetSession) {
			record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest, "target_session is reserved for the listener's takeover copies", "target_session")
			return
		}
		sourceSession := strings.TrimSpace(body.SourceSession)
		aliasSource := isTaskSubagentAddress(sourceSession)
		aliasTarget := isTaskSubagentAddress(targetSession)
		aliasSend := aliasSource || aliasTarget
		if caller, ok := brokerCaller(r); ok && caller.Delegated &&
			(body.SourceSession == "" || body.SourceSession != caller.Session || targetSession == "" || request.Role != "" || aliasSend) {
			record.refuseWith(w, http.StatusForbidden, outcomeCapabilityRefused, delegationOnlyRefusal())
			return
		}
		senderSession := sourceSession
		recipientSession := targetSession
		plain := (body.Source == "" || body.Source == "agent") && request.Role == "" && request.KeepFor == "" &&
			(body.Handoff == nil || !*body.Handoff)
		if err := taskSubagentRefusal(sourceSession, targetSession, plain); err != nil {
			record.refuseSend(w, err)
			return
		}
		if aliasSource {
			var ok bool
			senderSession, ok = contracts.TaskSubagentOwner(sourceSession)
			if !ok {
				record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest, "invalid task subagent address", "source_session")
				return
			}
			body.SourceSession = sourceSession
		}
		if aliasTarget {
			var ok bool
			recipientSession, ok = contracts.TaskSubagentOwner(targetSession)
			if !ok {
				record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest, "invalid task subagent address", "target_session")
				return
			}
		}
		if refusal := sessionNotBound(r, logger, senderSession); refusal != "" {
			record.refuse(w, http.StatusForbidden, outcomeCapabilityRefused, refusal, "source_session")
			return
		}
		keepFor, refused := parseKeepFor(w, r, d, record, request.KeepFor, request.Role)
		if refused {
			return
		}
		if refuseRoleMark(w, r, d, record, request.Role) {
			return
		}
		if refusal := edgeSenderRefusal(r, strings.TrimSpace(body.Source), senderSession); refusal != nil {
			record.refuseWith(w, refusal.status, outcomeCapabilityRefused, refusal.body)
			return
		}
		if targetSession == "" {
			record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest, "target_session is required", "target_session")
			return
		}
		if !natsgrant.SessionToken(targetSession) {
			record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest, "target_session must be valid UTF-8 and contain no dots, wildcards (* or >), whitespace, or control characters", "target_session")
			return
		}
		if strings.TrimSpace(body.Message) == "" {
			record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest, "message is required", "message")
			return
		}
		message, field, bodyExpectsReply := validateMessageBody(body)
		if message != "" {
			record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest, message, field)
			return
		}
		item := contracts.AgentSendEnvelope(targetSession, body.IdempotencyKey, listenerMessage(body, bodyExpectsReply))
		item.Role = request.Role
		placed := placeSessionCopy(logger, &item, targetSession, request.Project, body.IdempotencyKey != "")
		record.item = &item
		var ofCaller error
		if aliasSend {
			if mode, err := native.DeliveryMode(item.Payload); mode != "" || err != nil {
				ofCaller = &errSendRefused{status: http.StatusForbidden, outcome: outcomeCapabilityRefused,
					text: "task subagent addresses cannot carry a targeted delivery mode", fields: []string{"payload"}}
			}
		}
		if refusal := d.dispatchFieldRefusal(r, "source"); item.Source == "dispatch" && refusal != "" {
			ofCaller = &errSendRefused{status: http.StatusForbidden, outcome: outcomeCapabilityRefused, text: refusal, fields: []string{"source"}}
		}
		if err := sendRefusal(d, item, placed.subject, placed.msgID, ofCaller); err != nil {
			record.refuseSend(w, err)
			return
		}
		classed, err := d.classifySend(&item, placed.msgID, sendClassAsk{controllerDelivery: request.ControllerDelivery,
			searchIntake: request.SearchIntake, guardAutomatic: request.GuardAutomaticDelivery, deliberate: d.deliberateSessionSend(r, record, item)})
		if err != nil {
			record.refuseSend(w, err)
			return
		}
		searchIntake, guarded := classed.searchIntake, classed.guarded
		if classed.automatic {
			body.Handoff = new(false)
			request.Handoff = body.Handoff
		}
		chargeItem := item
		if aliasSource {
			chargeItem.SourceSession = senderSession
		}
		ended, admitted := admitReports(w, d, record)
		if !admitted {
			return
		}
		defer ended()
		charge, admitted := d.senderLimit.admit(w, r, record, chargeItem)
		if !admitted {
			return
		}
		defer charge.settle()
		sender := senderOf(r, item)
		if aliasSource {
			registered, err := taskSubagentRegistered(ctx, d.registry, senderSession, sourceSession)
			if err != nil {
				record.refuseBusUnavailable(w, err)
				return
			}
			if !registered {
				record.refuse(w, http.StatusForbidden, outcomeCapabilityRefused, "the parent has not registered this task subagent address", "source_session")
				return
			}
			sender.tokenSession = sourceSession
		}
		keep := bus.KeepFor(keepFor, item.DedupeKey)
		keyed := ""
		if body.IdempotencyKey != "" {
			keyed = placed.msgID
		}
		var repeat *keyedRepeat
		if item.Role != "" {
			var answered bool
			if repeat, answered = lookUpKeyedRepeat(ctx, r, w, d, record, &item, sender, body.ExpectsReply, keyed, false); answered {
				return
			}
			if repeat == nil {
				holder, holderEpoch, err := readRoleClaimHolder(ctx, *d.delivery, item.Role)
				if err != nil {
					refuseRoleClaimRead(w, record, item.Role, err)
					return
				}
				if holder == targetSession {
					item.HolderEpoch = envelopeHolderEpoch(holderEpoch)
				} else {
					class, caller := roleSendCaller(r, d.dispatchPrincipal, item.SourceSession)
					eventline.NewRoleSend(eventline.ViaSend, item.Role, class, caller).Write()
					if repeat = answerRoleSend(ctx, r, w, d, record, charge, &item, sender, request, targetSession, holder, keyed, bus.ForwardKeep(placed.subject, keep)); repeat == nil {
						return
					}
				}
			}
		}
		found, foundState, err := d.shownSessionEntry(ctx, r, recipientSession, sendRequestBound(sendSessionReadTimeout), notGone)
		var away nativeRecipient
		if !aliasTarget {
			away = d.recipientOf(ctx, recipientSession, found, err)
		}
		hidden, confErr := edgeScopeOf(r, nil).hidesRecipient(ctx, d.sessions, recipientSession, found, err, away)
		if hidden && !aliasTarget {
			confErr = d.recipientAsUnknown(ctx, recipientSession, away).err
		}
		if confErr != nil {
			record.refuseBusUnavailable(w, confErr)
			return
		}
		if hidden {
			record.refuseWith(w, http.StatusNotFound, outcomeNoLiveSession, unknownSession(targetSession))
			return
		}
		hold, registered := d.privateProjects.holdOf(r), err == nil
		sought, err := d.soughtAway(ctx, hold, recipientSession, found, foundState, err, away)
		if untold := sought.unseen != nil || !sought.recorded && (sought.away.path == onNewPath || registered && err != nil); untold && !aliasTarget {
			sought.away = d.recipientAsUnknown(ctx, recipientSession, sought.away)
		}
		if unread := cmp.Or(sought.recordErr, err); unread != nil && !errors.Is(unread, nats.ErrKeyNotFound) {
			record.refuseBusUnavailable(w, unread)
			return
		}
		if aliasTarget && err != nil {
			if _, needsList := sought.withAgent(legionEntryRead{}, hold); needsList {
				refuseWithoutList(w, record)
				return
			}
			record.refuseWith(w, http.StatusNotFound, outcomeNoLiveSession, unknownSession(targetSession))
			return
		}
		if aliasTarget {
			registered, interestErr := taskSubagentRegistered(ctx, d.registry, recipientSession, targetSession)
			if interestErr != nil {
				record.refuseBusUnavailable(w, interestErr)
				return
			}
			if !registered {
				record.refuseWith(w, http.StatusNotFound, outcomeNoLiveSession, unknownSession(targetSession))
				return
			}
		}
		target := sendTarget{soughtSession: sought, sessionID: recipientSession, hasEntry: err == nil, alias: aliasTarget, repeat: repeat}
		wakeKey := bus.MsgIDKey(item)
		if keep.For > 0 && target.repeat == nil && !sessionIsLive(target.state) {
			result, stored, live := resolveMarkedKeepSend(ctx, r, w, d, record, charge, &item, sender, request, targetSession, keyed, bus.ForwardKeep(placed.subject, keep))
			if !live && stored == nil {
				return
			}
			if stored != nil {
				target.repeat = stored
			} else {
				target.entry, target.state, target.hasEntry = result.Entry, result.HolderState, true
			}
		}
		stampSession := item.SourceSession
		if aliasSource {
			stampSession = senderSession
		}
		readers := d.privateProjects.directReaders(target.entry)
		if item.Role != "" {
			readers = contracts.SubjectProjects(contracts.RoleTopicPrefix + item.Role)
		}
		probe := func(ctx context.Context) (relayProbe, error) {
			return stampWhileProbing(ctx, d, recipientSession, stampSession, &item, readers...)
		}
		var entryRead legionEntryRead
		if !target.namesProjects() {
			if _, _, answered := d.handoff.handOffSend(ctx, w, logger, record, sender, &item, legionHandoffTarget{session: targetSession, optedOut: true, read: &entryRead, hold: hold, unseen: target.unseen}); answered {
				return
			}
			var needsList bool
			if target.soughtSession, needsList = target.withAgent(entryRead, hold); needsList {
				refuseWithoutList(w, record)
				return
			}
		}
		if item.Role == "" {
			var answered bool
			if target.repeat, answered = lookUpKeyedRepeat(ctx, r, w, d, record, &item, sender, body.ExpectsReply, keyed, target.unplaced(entryRead, hold)); answered {
				return
			}
		}
		var handed *legionHandedOff
		decision, err := decideSend(ctx, d, &target, sendDuty{
			address: targetSession, subject: placed.subject, item: item, connectedOnly: request.ConnectedOnly, probe: probe,
			handOff: func(ctx context.Context) (bool, *keyedRepeat, error) {
				var stored *keyedRepeat
				var answered bool
				handed, stored, answered = d.handoff.handOffSend(ctx, w, logger, record, sender, &item, legionHandoffTarget{
					session: targetSession, stampSender: true,
					checkFinishedBody: d.stampedTooLarge,
					optedOut:          optedOutOfHandoff(body) || request.ConnectedOnly, read: &entryRead,
					hold: hold, msgID: keyed, unseen: target.unseen,
				})
				answered = answered || answerStoredHandoff(ctx, r, w, d, record, &item, sender, body.ExpectsReply, stored)
				return handed != nil, stored, sendAnswered(answered)
			},
		})
		var unread *sessionUnreadError
		switch {
		case errors.Is(err, errSendAnswered):
			return
		case errors.As(err, &unread):
			code := listenerwire.CodeBusUnanswered
			if target.repeat != nil {
				code = listenerwire.CodeMaybeStored
			}
			record.write(probeUnread(w, code, unread.sessionID, unread.err), outcomeBusUnavailable)
			return
		case err != nil:
			record.refuseBusUnavailable(w, err)
			return
		}
		repeat = target.repeat
		wake := func() {
			if decision.wakeOwed {
				if target.unseen == nil {
					woken, agent := target.away.woken(targetSession, entryRead)
					reportAgentWake(d, logger, woken, wakeKey, agent)
				}
				charge.woke()
			}
		}
		switch decision.outcome {
		case listenerwire.DispatchOutcomeHandedOff:
			record.accept(w, handoffSendResponse(item, body.ExpectsReply, handed.TargetSession, false))
			return
		case listenerwire.DispatchOutcomeUnknown:
			wake()
			record.refuseWith(w, http.StatusNotFound, outcomeNoLiveSession, target.refusal(ctx, d.sessions, targetSession, hold))
			return
		case listenerwire.DispatchOutcomeRefused:
			wake()
			record.refuse(w, http.StatusForbidden, outcomeCapabilityRefused, decision.refusal)
			return
		}
		send := request.DirectSend
		enrolment := func() (epoch, streamID string) { return "", "" }
		if repeat == nil && body.IdempotencyKey != "" && d.consumers != nil {
			enrolment = enrollWhileProbing(ctx, d, logger, target, item, send, request.ConnectedOnly,
				arrived.Add(listenerSendRequestBudget-sendRequestBound(directSendPublishReserve)))
		}
		if target.hasEntry {
			probed := target.judgeEntry(ctx, logger, probe)
			if !probed {
				item.Sender = senderStamp(ctx, d.clk(), d.registry, d.sessions, stampSession, readers...)
			}
		}
		if target.onNewPath() {
			item.Sender = senderStamp(ctx, d.clk(), d.registry, d.sessions, stampSession, readers...)
		}
		epoch, streamID := enrolment()
		state, lastSeen := target.judged.state(), target.entry.UpdatedAt
		if !target.hasEntry {
			lastSeen = recordedLastSeen(target.entry, target.known)
		}
		duplicate := false
		switch {
		case repeat != nil && repeat.unread != nil:
			wake()
			record.refuseBusUnavailable(w, repeat.unread)
			return
		case repeat != nil:
			duplicate = record.answerStored(&item, repeat.held, sender)
		default:
			if err := d.stampedTooLarge(item); err != nil {
				wake()
				record.refuseBusUnavailable(w, err)
				return
			}
<<<<<<< HEAD
		}
		state, lastSeen := target.judged.state(), target.entry.UpdatedAt
		if !target.hasEntry {
			lastSeen = recordedLastSeen(target.entry, target.known)
		}
		if repeat == nil && (request.ConnectedOnly || aliasTarget) && !target.judged.connected() {
			wake()
			record.refuse(w, http.StatusConflict, outcomeSessionStopped, "the session is stopped")
			return
		}
		var original bus.StoredAck
		var epoch, streamID string
		send := request.DirectSend
		if repeat == nil && body.IdempotencyKey != "" && item.ControllerDelivery == contracts.ControllerDeliveryDeliberate && d.consumers != nil {
			epoch, streamID = directSendReceiver(ctx, d, logger, target, item, send, request.ConnectedOnly,
				arrived.Add(listenerSendRequestBudget-sendRequestBound(directSendPublishReserve)))
		}
		publish := func(ctx context.Context, item contracts.Envelope) (bus.StoredAck, error) {
			if item.Role != "" {
				if err := roleCopyAdmissionTooLarge(d.client, item.Role, item, keep); err != nil {
					return bus.StoredAck{}, err
=======
			if (request.ConnectedOnly || aliasTarget) && !target.judged.connected() {
				wake()
				record.refuse(w, http.StatusConflict, outcomeSessionStopped, "the session is stopped")
				return
			}
			var original bus.StoredAck
			publish := func(ctx context.Context, item contracts.Envelope) (bus.StoredAck, error) {
				if item.Role != "" {
					if err := roleCopyAdmissionTooLarge(d.client, item.Role, item, keep); err != nil {
						return bus.StoredAck{}, err
					}
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
				}
				if epoch != "" {
					var err error
					original, err = d.client.PublishEnrolledDirectSend(ctx, placed.subject, item, placed.msgID, *send, epoch)
					return original, err
				}
				return d.client.PublishAckAsKeptFor(ctx, placed.subject, item, placed.msgID, keep)
			}
<<<<<<< HEAD
			if guarded {
				return d.client.PublishAutomaticEnvelope(ctx, recipientSession, placed.subject, item, placed.msgID, keep)
			}
			if epoch != "" {
				var err error
				original, err = d.client.PublishEnrolledDirectSend(ctx, placed.subject, item, placed.msgID, *send, epoch)
				return original, err
			}
			return d.client.PublishAckAsKeptFor(ctx, placed.subject, item, placed.msgID, keep)
		}
		duplicate := false
		if repeat != nil && repeat.unread != nil {
			wake()
			record.refuseBusUnavailable(w, repeat.unread)
			return
		}
		if repeat != nil {
			duplicate = record.answerStored(&item, repeat.held, sender)
		} else {
=======
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
			var handed *legionHandedOff
			handed, duplicate, err = publishSend(ctx, d.client, placed.subject, publish, record, sender, &item, keyed != "")
			if guarded && errors.Is(err, bus.ErrAutomaticDeliveryIneligible) && !leavesStoreUnsettled(err) {
				wake()
				refusal := listenerwire.APIError{Error: bus.ErrAutomaticDeliveryIneligible.Error()}
				if searchIntake {
					refusal.Code = listenerwire.CodeSearchIntakeController
				}
				record.refuseWith(w, http.StatusConflict, outcomeCapabilityRefused, refusal)
				return
			}
			if handed != nil {
				if recipient, answers := storedHandoffRecipient(ctx, d, edgeScopeOf(r, nil), hold, item, handed); answers {
					record.accept(w, handoffSendResponse(item, body.ExpectsReply, recipient, duplicate))
					return
				}
				decision.wakeOwed = false
			}
			if err == nil && !original.Duplicate && original.Sequence != 0 {
				originCtx, cancel := clock.WithShownTimeout(d.clk(), ctx, directSendProofWriteBudget)
				select {
				case <-d.consumers.relay.recordDirectSendOrigin(
					bus.DirectSendAttempt{Session: targetSession, Message: send.MessageID, Attempt: send.Attempt},
					bus.DirectSendPublication{StreamID: streamID, Sequence: original.Sequence, EventID: item.EventID, Epoch: epoch}):
				case <-originCtx.Done():
				}
				cancel()
			}
			if err != nil {
				wake()
				record.refuseBusUnavailable(w, err)
				return
			}
		}
		wake()
		if target.state == session.Unresponsive && !duplicate {
			d.sendsToUnresponsive.Inc()
		}
		answered := target.judged.recipient(target.state)
		record.accept(w, listenerwire.SendResponse{
			Envelope:       sender.authorization.envelope(item),
			ExpectsReply:   expectsReplyAnswer(body.ExpectsReply, item.ExpectsReply),
			Recipient:      targetSession,
			RecipientState: answered,
			State:          state,
			LastSeen:       lastSeen,
			Duplicate:      duplicate,
		})
	}
}

const daemonCleanStopSkew = 5 * time.Minute

func notRegisteredAfter(r *http.Request) (millis int64, named, valid bool) {
	asked := strings.TrimSpace(r.URL.Query().Get("if_not_registered_after"))
	if asked == "" {
		return 0, false, false
	}
	millis, err := strconv.ParseInt(asked, 10, 64)
	return millis, true, err == nil && millis > 0
}

func daemonCleanStop(r *http.Request, millis int64, valid bool, now time.Time) bool {
	return valid && millis <= now.Add(daemonCleanStopSkew).UnixMilli() && daemonCaller(r)
}

func deleteSessionHandler(d *listenerDeps, logger *logging.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		answer := &deregistrationWriter{ResponseWriter: w, request: r, caller: eventline.DeregistrationBySession, result: eventline.DeregistrationDeleted}
		w = answer
		sessionID := strings.TrimPrefix(r.URL.Path, "/v1/sessions/")
		if sessionID == "" {
			writeJSONError(w, http.StatusBadRequest, "session_id is required", "session_id")
			return
		}
		moment, named, valid := notRegisteredAfter(r)
		if daemonCleanStop(r, moment, valid, time.Now()) {
			answer.caller = eventline.DeregistrationByDaemonCleanStop
		} else if refusal := sessionNotBound(r, logger, sessionID); refusal != "" {
			writeJSONError(w, http.StatusForbidden, refusal, "session_id")
			return
		}
		conditions := session.DeleteConditions{ClientInstanceID: strings.TrimSpace(r.URL.Query().Get("client_instance_id"))}
		if named {
			if !valid {
				writeJSONError(w, http.StatusBadRequest,
					"if_not_registered_after must be a unix timestamp in milliseconds", "if_not_registered_after")
				return
			}
			conditions.NotRegisteredAfter = moment
		}
		ctx, cancel := clock.WithShownTimeout(d.clk(), r.Context(), listenerSendRequestBudget)
		defer cancel()
		hidden, rule, err := sessionMutationHidden(ctx, r, d.privateProjects, d.sessions, d.known, sessionID)
		if err != nil {
			writeSessionMutationError(ctx, w, err)
			return
		}
		if hidden {
			if conditions == (session.DeleteConditions{}) {
				w.WriteHeader(http.StatusOK)
			} else {
				writeJSON(w, http.StatusOK, listenerwire.DeleteSessionResponse{Deleted: new(true)})
			}
			return
		}
		stopped, entryErr := d.sessions.Get(sessionID)
		held := entryErr == nil
		recordStop := func() {
			if !held {
				return
			}
			if err := d.known.TouchWithin(ctx, sessionID, stopped, sentSeries(d.checkCounters.RecordWrites, "term", "clean_stop")); err != nil {
				logger.Warn("known-session record not moved on at a clean stop",
					slog.String("session_id", sessionID), slog.String("error", err.Error()))
			}
		}
		var last session.Stopping
		copyScope := func(ctx context.Context, stopping session.Stopping) error {
			stopped = stopping.Entry
			last = stopping
			err := d.known.RecordStopScopeWithin(ctx, sessionID, stopping, sentSeries(d.checkCounters.RecordWrites, "term", "clean_stop"))
			if err != nil && !errors.Is(err, session.ErrStopRevisionMoved) {
				logger.Warn("listener could not copy a stopping session's scope onto its known-session record; the stop is answered as failed and deletes nothing",
					slog.String("session_id", sessionID), slog.String("error", err.Error()))
			}
			return err
		}
		outcome, err := d.sessions.StopWithin(ctx, sessionID, conditions, copyScope, rule.checks()...)
		endedAt := d.clk().Now()
		if errors.Is(err, errSessionHeld) || errors.Is(err, session.ErrEntryUnjudged) {
			writeSessionMutationError(ctx, w, err)
			return
		}
		if err != nil {
			writeStoreError(ctx, w, err, listenerwire.FaultStatus)
			return
		}
		stopPresence := func() {
			switch {
			case conditions.ClientInstanceID != "":
				d.presence.stopped(ctx, sessionID, conditions.ClientInstanceID, endedAt)
			case last.Record:
				d.presence.stopped(ctx, sessionID, last.Entry.ClientInstanceID, endedAt)
			}
		}
		deleting := context.WithoutCancel(r.Context())
		if conditions == (session.DeleteConditions{}) {
			if outcome != session.EntryDeleted {
				writeStoreError(ctx, w, fmt.Errorf("delete session %s: the registration changed under each delete: %w", sessionID, session.ErrWriteConflict), listenerwire.FaultStatus)
				return
			}
			recordStop()
			stopPresence()
			w.WriteHeader(http.StatusOK)
			d.consumers.deleteAfterAnswer(deleting, d, sessionID)
			return
		}
		switch outcome {
		case session.EntryDeleted:
			recordStop()
			stopPresence()
			writeJSON(w, http.StatusOK, listenerwire.DeleteSessionResponse{Deleted: new(true)})
			d.consumers.deleteAfterAnswer(deleting, d, sessionID)
		case session.EntryKeptForAnotherInstance:
			stopPresence()
			answer.result = eventline.DeregistrationKeptAnotherInstance
			writeJSON(w, http.StatusOK, listenerwire.DeleteSessionResponse{
				Deleted: new(false),
				Reason:  "the registration belongs to another client instance",
			})
		case session.EntryKeptForALaterRegistration:
			answer.result = eventline.DeregistrationKeptLaterRegistration
			writeJSON(w, http.StatusOK, listenerwire.DeleteSessionResponse{
				Deleted: new(false),
				Reason:  "the registration was written after the moment the delete belongs to",
			})
		default:
			answer.result = eventline.DeregistrationKeptLostRace
			writeJSON(w, http.StatusOK, listenerwire.DeleteSessionResponse{
				Deleted: new(false),
				Reason:  "the registration changed while it was being removed",
			})
		}
	}
}

type deregistrationWriter struct {
	http.ResponseWriter
	request   *http.Request
	caller    eventline.DeregistrationCaller
	result    eventline.DeregistrationResult
	committed bool
}

func (w *deregistrationWriter) commit(status int) {
	if w.committed || status < http.StatusOK {
		return
	}
	w.committed = true
	result := w.result
	switch {
	case status >= 400 && status < 500:
		result = eventline.DeregistrationRefused
	case status >= 500:
		result = eventline.DeregistrationUnavailable
	}
	eventline.NewDeregistration(result, w.caller, callerContext(w.request).Err() != nil).Write()
}

func (w *deregistrationWriter) WriteHeader(status int) {
	w.commit(status)
	w.ResponseWriter.WriteHeader(status)
}

func (w *deregistrationWriter) Write(body []byte) (int, error) {
	w.commit(http.StatusOK)
	return w.ResponseWriter.Write(body)
}

func (w *deregistrationWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

const dispatchPostField = "dispatch_post"

func refuseDispatchPost(w http.ResponseWriter, r *http.Request, d *listenerDeps, record *requestRecord, request listenerwire.PublishRequest) bool {
	post := request.DispatchPost
	if post == nil {
		return false
	}
	if refusal := d.dispatchFieldRefusal(r, dispatchPostField); refusal != "" {
		record.refuse(w, http.StatusForbidden, outcomeCapabilityRefused, refusal, dispatchPostField)
		return true
	}
	var message string
	switch {
	case !strings.HasPrefix(request.Topic, contracts.RoleTopicPrefix):
		message = dispatchPostField + " is taken only on a publish to a role's topic (" + contracts.RoleTopicPrefix + "<role>)"
	case request.Source != "dispatch":
		message = dispatchPostField + " is taken only on a publish whose source is dispatch"
	case request.SourceSession != "":
		message = dispatchPostField + " is taken only on a publish that names no source_session"
	case !bus.ValidDispatchPost(*post):
		message = fmt.Sprintf("%s names no Dispatch post: its kind must be %s or %s and its id a UUID in lower case, not kind %q and id %q",
			dispatchPostField, listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage, post.Kind, post.ID)
	default:
		return false
	}
	record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest, message, dispatchPostField)
	return true
}

var publisherLanes = []string{listenerLanePrefix, bus.DispatchTopicPrefix, contracts.GithubTopicPrefix, contracts.CITopicPrefix, native.ProgramTopicPrefix}

func publisherSourceRefusal(source string) string {
	source = strings.TrimSpace(source)
	if publisher, ok := contracts.PublisherOf(source); ok {
		return "source " + source + " is refused: only " + publisher + " writes it, and a session reads a message under it as that publisher's own; name source agent, or none"
	}
	return ""
}

func publishHandler(d *listenerDeps, logger *logging.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r = authorizeMailRequest(r, d)
		arrived := d.clk().Now()
		record, w := beginMessageRoute(w, r, logger, publishRoute)
		record.finishedBodyRefused = d.finishedBodyRefused
		if r.Method != http.MethodPost {
			record.refuse(w, http.StatusMethodNotAllowed, outcomeInvalidRequest, "method not allowed")
			return
		}
		var request listenerwire.PublishRequest
		if status, message := readAPIBody(w, r, &request); status != 0 {
			record.refuseBody(w, status, message)
			return
		}
		if lane, isRole := strings.CutPrefix(request.Topic, contracts.RoleTopicPrefix); isRole {
			record.enterRoleSend(r, d.dispatchPrincipal, eventline.ViaPublish, cmp.Or(store.RoleClaimKeyOf(lane), lane), request.SourceSession)
		}
		publishMessage(w, r, d, logger, record, request, arrived, nil)
	}
}

func publishMessage(w http.ResponseWriter, r *http.Request, d *listenerDeps, logger *logging.Logger, record *requestRecord, request listenerwire.PublishRequest, arrived time.Time, vouched *vouchedSend) {
	record.lane = request.Topic
	record.source, record.sourceSession = request.Source, request.SourceSession
	if refusal := sessionNotBound(r, logger, strings.TrimSpace(request.SourceSession)); refusal != "" {
		record.refuse(w, http.StatusForbidden, outcomeCapabilityRefused, refusal, "source_session")
		return
	}
	if vouched == nil && isTaskSubagentAddress(strings.TrimSpace(request.SourceSession)) {
		record.refuse(w, http.StatusForbidden, outcomeCapabilityRefused, "task subagent addresses are only for plain direct agent messages", "source_session")
		return
	}
	lane, isRole := strings.CutPrefix(request.Topic, contracts.RoleTopicPrefix)
	keepRole := ""
	if isRole {
		keepRole = lane
	}
	keepFor, refused := parseKeepFor(w, r, d, record, request.KeepFor, keepRole)
	if refused {
		return
	}
	if request.ConnectedOnly && !isRole {
		record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest, "connected_only requires a role topic", "connected_only")
		return
	}
	if refuseDispatchPost(w, r, d, record, request) {
		return
	}
	if refusal := edgeSenderRefusal(r, strings.TrimSpace(request.Source), strings.TrimSpace(request.SourceSession)); refusal != nil {
		record.refuseWith(w, refusal.status, outcomeCapabilityRefused, refusal.body)
		return
	}
	fromDispatch := d.dispatchFieldRefusal(r, "source") == ""
	takenFromDispatch := vouched != nil ||
		request.Source == "dispatch" && fromDispatch && (request.DispatchPost != nil || keepFor > 0)
	if refusal, field := routeSourceRefusal(d.client, request.Source, request.SourceSession, vouched.firstPublishedOn(request.Topic)); refusal != "" {
		record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest, refusal, field)
		return
	}
	if !takenFromDispatch {
		if refusal := publisherSourceRefusal(request.Source); refusal != "" {
			record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest, refusal, "source")
			return
		}
	}
	if strings.TrimSpace(request.Topic) == "" {
		record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest, "topic is required", "topic")
		return
	}
	if strings.TrimSpace(request.Message) == "" {
		record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest, "message is required", "message")
		return
	}
	if refusal := edgePublishRefusal(r, request.Topic); refusal != nil {
		record.refuseWith(w, refusal.status, outcomeNotInProject, refusal.body)
		return
	}
	if refusal := d.privateProjects.holdOf(r).publishRefusal(request.Topic); refusal != nil {
		if refusal.retryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(refusal.retryAfter))
		}
		record.refuseWith(w, refusal.status, outcomeNotInProject, refusal.body)
		return
	}
	if !strings.HasPrefix(request.Topic, bus.NotificationTopicPrefix) {
		record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest, "topic must begin with "+bus.NotificationTopicPrefix, "topic")
		return
	}
	if strings.HasPrefix(request.Topic, contracts.AgentTopicPrefix) {
		record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest, "cannot publish to agent topics; use /v1/messages/send for direct agent messages")
		return
	}
	for _, prefix := range publisherLanes {
		if strings.HasPrefix(request.Topic, prefix) {
			record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest,
				"cannot publish to "+prefix+" topics; its publishers write that lane straight to NATS with their own users, and this route takes no caller's message for it", "topic")
			return
		}
	}
	for _, form := range contracts.TopicForms(strings.TrimSpace(request.Topic)) {
		if bus.IsLegionWakeSubject(form) {
			record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest,
				"cannot publish to "+form+"; the listener alone reports a Legion pod wake", "topic")
			return
		}
		if bus.IsLegionReportSubject(form) {
			record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest,
				"cannot publish to "+form+"; the listener alone reports a Legion daemon's message", "topic")
			return
		}
		if native.ParseAgentInputSubject(form).Class != native.AgentInputOutside {
			record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest,
				"cannot publish to "+form+"; only the project's daemon writes an agent's input (notifications.legion.<project>.input.v1.), straight to NATS", "topic")
			return
		}
	}
	message, field, bodyExpectsReply := validateMessageBody(request.MessageBody)
	if message != "" {
		record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest, message, field)
		return
	}
	if request.DedupeKey != "" && request.IdempotencyKey != "" {
		record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest, "dedupe_key and idempotency_key are mutually exclusive", "dedupe_key", "idempotency_key")
		return
	}
	if strings.HasPrefix(request.DedupeKey, roleForwardDedupePrefix) {
		record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest, "dedupe_key must not begin with the reserved prefix "+roleForwardDedupePrefix, "dedupe_key")
		return
	}
	if vouched == nil && strings.HasPrefix(request.DedupeKey, contracts.TakeoverKeyPrefix) {
		record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest, "dedupe_key must not begin with the reserved prefix "+contracts.TakeoverKeyPrefix, "dedupe_key")
		return
	}
	if contracts.IsLegionDaemonKey(request.DedupeKey) {
		record.legionKey = decideLegionKey(d.legionKeyPolicy, daemonCaller(r))
		if record.legionKey.refuses() {
			record.refuse(w, http.StatusForbidden, outcomeCapabilityRefused, legionKeyRefusal, "dedupe_key")
			return
		}
	}
	if request.DedupeKey != "" && request.Source == "dispatch" && vouched == nil {
		record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest, "dedupe_key cannot be chosen for a dispatch envelope", "dedupe_key")
		return
	}
	dedupeKey := bus.PublishDedupePrefix + id.New()
	switch {
	case request.DedupeKey != "":
		dedupeKey = request.DedupeKey
	case request.IdempotencyKey != "":
		dedupeKey = bus.PublishDedupePrefix + request.IdempotencyKey
	}
	item := contracts.MessageEnvelope(listenerMessage(request.MessageBody, bodyExpectsReply), request.Topic, dedupeKey)
	switch {
	case vouched != nil:
		item = vouched.envelope
	case request.DispatchPost != nil:
		item.SourceEventID = bus.DispatchPostEventID(*request.DispatchPost)
	}
	record.item = &item
	if takenFromDispatch && (vouched == nil || item.Source == "dispatch") {
		historical := false
		switch {
		case vouched == nil:
			item.ControllerDelivery = request.ControllerDelivery
		case item.DispatchDeliberate != 0:
			item.ControllerDelivery = item.DispatchDeliveryClass()
			item.DispatchDeliberate = 0
		case isRole && item.ControllerDelivery == "":
			item = ordinaryLaneRoleCopy(classifyLegacyRoleCopy(item, lane), lane)
			historical = item.ControllerDelivery == ""
		}
		if isRole && vouched == nil && refuseClasslessDispatch(w, record, item) {
			return
		}
		if !historical && (!contracts.IsDispatchDeliveryClass(item.ControllerDelivery) || item.ControllerDelivery == contracts.ControllerDeliverySearch) {
			err := bus.ControllerDeliveryClassError(item.Topic, item)
			record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest, err.Error(), controllerDeliveryField)
			return
		}
		if item.ControllerDelivery == contracts.ControllerDeliveryRoutine {
			request.Handoff = new(false)
		}
	} else if request.ControllerDelivery != "" {
		record.refuse(w, http.StatusForbidden, outcomeCapabilityRefused,
			"controller_delivery requires the authenticated Dispatch source", controllerDeliveryField)
		return
	} else if isRole && d.deliberateSessionSend(r, record, item) {
		item.ControllerDelivery = contracts.ControllerDeliveryDeliberate
	}
	if err := item.ValidateSend(); err != nil {
		record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest, err.Error())
		return
	}
	if part, refused := native.RefusedSubjectPart(request.Topic); refused {
		reason := "a message is stored under one topic"
		if isRole {
			reason = "a role topic names one role"
		}
		record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest,
			"cannot publish to "+request.Topic+": "+reason+", so no part of it between two dots is empty or holds a *, a >, white space or a control character; it holds "+strconv.QuoteToASCII(part), "topic")
		return
	}
	if isRole {
		if err := roleLaneProjectError(lane); err != nil {
			record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest, err.Error(), "topic")
			return
		}
	}
	budget, cancelBudget := d.clk().WithDeadline(r.Context(), arrived.Add(listenerSendRequestBudget))
	defer cancelBudget()
	ctx, cancel := clock.WithShownDeadline(budget)
	defer cancel()
	msgID := bus.StoredMsgID(item)
	if request.IdempotencyKey != "" {
		msgID = bus.KeyedMsgID(item, item.Topic)
	}
	if refuseTooLargeToPublish(w, d, record, item, msgID) {
		return
	}
	if d.client.ReachesNoSession(request.Topic) && d.client.AskDeployedSubjects().Uncaptured(ctx, request.Topic) {
		record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest,
			"no stream subject captures "+request.Topic+", so no session would receive it; publish to a notifications.team.<name> topic instead", "topic")
		return
	}
	ended, admitted := admitReports(w, d, record)
	if !admitted {
		return
	}
	defer ended()
	charge, admitted := d.senderLimit.admit(w, r, record, item)
	if !admitted {
		return
	}
	defer charge.settle()
	if isRole {
		role, roleWarning := d.registry.ReadRole(lane, roles.Valid)
		var warnings []string
		if roleWarning != "" {
			warnings = []string{roleWarning}
		}
		window, cancelWindow := d.clk().WithDeadline(r.Context(), arrived.Add(publishDeliveryWindow))
		defer cancelWindow()
		ctx, cancel := clock.WithShownDeadline(window)
		defer cancel()
		keep := bus.KeepFor(keepFor, item.DedupeKey)
		keep.Receipts = daemonSendsAsItself(r, item)
		receiptProject := ""
		if item.SourceSession == "" && contracts.IsLegionOutboxKey(request.DedupeKey) && (request.Keep == nil || *request.Keep) {
			project, _, _ := contracts.CanonicalRole(role)
			if proved := provedDaemonProject(r); proved == project {
				receiptProject = proved
			}
		}
		sendToRole(ctx, w, r, edgeScopeOf(r, nil), d.privateProjects.holdOf(r), record, d, item, senderOf(r, item), request, role, arrived, warnings, keep, receiptProject, vouched)
		return
	}
	jetStream := d.client.PublishTakesJetStream(ctx, item.Topic)
	var recipients, connected *int
	if !daemonCaller(r) {
		recipients, connected = recipientCounts(r.Context(), d, item.Topic, item.SourceSession, jetStream)
	}
	item.Sender = senderStamp(ctx, d.clk(), d.registry, d.sessions, item.SourceSession, contracts.SubjectProjects(item.Topic)...)
	if err := d.stampedTooLarge(item); err != nil {
		record.refuseBusUnavailable(w, err)
		return
	}
	if reportsPublishBusCalls() {
		logger.Info("listener publish entering bus call", slog.String("topic", item.Topic))
	}
	publish := func(ctx context.Context, item contracts.Envelope) (bus.StoredAck, error) {
		return d.client.PublishAckOn(ctx, item, msgID, jetStream)
	}
	duplicate, err := publishHeld(ctx, d.client, item.Topic, publish, record, senderOf(r, item), &item)
	if err != nil {
		if reportsPublishBusCalls() {
			logger.Info("listener publish bus call failed", slog.String("topic", item.Topic), slog.String("error", err.Error()))
		}
		record.refuseBusUnavailable(w, err)
		return
	}
	record.accept(w, listenerwire.PublishResponse{
		Envelope:            mailAuthorizationOf(ctx).envelope(item),
		ExpectsReply:        expectsReplyAnswer(request.ExpectsReply, item.ExpectsReply),
		Recipients:          recipients,
		RecipientsConnected: connected,
		Duplicate:           duplicate,
	})
}

const sessionInterestReadTimeout = 1 * time.Second

func sessionInfoFor(ctx context.Context, clk clock.Timeouts, lists *roleLists, entry session.ListEntry) (listenerwire.SessionInfo, error) {
	registry := lists.registry
	held, err := lists.heldBy(ctx, entry.SessionID)
	if err != nil {
		return listenerwire.SessionInfo{}, err
	}
	info := sessionInfoWith(entry, held)
	readCtx, cancel := clock.WithShownTimeout(clk, ctx, sendRequestBound(sessionInterestReadTimeout))
	defer cancel()
	interest, err := registry.Get(readCtx, entry.SessionID)
	switch {
	case errors.Is(err, nats.ErrKeyNotFound):
		return info, nil
	case interestReadAnswered(err):
		return info, err
	case err != nil:
		return listenerwire.SessionInfo{}, err
	}
	if interest.Topics != nil {
		info.Topics = interest.Topics
	}
	return info, nil
}

func sessionInfoWith(entry session.ListEntry, held []string) listenerwire.SessionInfo {
	return listenerwire.SessionInfo{
		SessionID:        entry.SessionID,
		State:            entry.State,
		MachineID:        entry.MachineID,
		Host:             entry.HostOrMachine(),
		MachineLabel:     entry.MachineLabel,
		TmuxPlace:        entry.TmuxPlace,
		Dir:              entry.Dir,
		Port:             entry.Port,
		Title:            entry.Title,
		Capabilities:     append([]string{}, entry.Capabilities...),
		SelfSubscribed:   entry.SelfSubscribed,
		Topics:           []string{},
		Roles:            held,
		UpdatedAt:        entry.UpdatedAt,
		LastSeen:         entry.UpdatedAt,
		Plugin:           entry.Plugin,
		PluginVersion:    entry.PluginVersion,
		Delivery:         entry.Delivery,
		ClientInstanceID: entry.ClientInstanceID,
	}
}

func interestReadAnswered(err error) bool {
	return errors.Is(err, store.ErrMalformedInterest) || errors.Is(err, bus.ErrRefused)
}

func writeInterestRecordUnreadable(w http.ResponseWriter, sessionID string, err error) {
	writeJSONError(w, listenerwire.FaultStatus, fmt.Sprintf(
		"envoy: the interest record of session %s is unreadable: %s", sessionID, err,
	))
}

func listedSessionInfo(registry *store.Registry, entry session.ListEntry, held []string) listenerwire.SessionInfo {
	if held == nil {
		held = []string{}
	}
	info := sessionInfoWith(entry, held)
	if interest, found := registry.Cached(entry.SessionID); found && interest.Topics != nil {
		info.Topics = interest.Topics
	}
	return info
}

func listedSessions(registry *store.Registry, sessions *session.SessionRegistry, list func(...session.ListOption) ([]session.ListEntry, error), include ...session.ListOption) ([]session.ListEntry, error) {
	if err := registry.Servable(); err != nil {
		return nil, err
	}
	if err := sessions.Servable(); err != nil {
		return nil, err
	}
	return list(include...)
}

var sessionsListing = []session.ListOption{session.AtStaleEpisodeStart()}

func listedSessionCount(registry *store.Registry, sessions *session.SessionRegistry) (int, error) {
	if err := registry.Servable(); err != nil {
		return 0, err
	}
	if err := sessions.Servable(); err != nil {
		return 0, err
	}
	return sessions.LiveCount(sessionsListing...), nil
}

func includes(selector, value string) bool {
	return slices.Contains(strings.Split(selector, ","), value)
}

func sessionsHandler(d *listenerDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		registry, sessions := d.registry, d.sessions
		query, refusal := listenerwire.ParseSessionsRawQuery(r.URL.RawQuery)
		if refusal != nil {
			writeSessionsQueryRefusal(w, refusal)
			return
		}
		list, held := sessions.List, d.heldRoles().at(r)
		readRoles := held.bySession
		if query.IDs != nil {
			list = func(include ...session.ListOption) ([]session.ListEntry, error) {
				return sessions.ListByIDs(query.IDs, include...)
			}
			readRoles = func(ctx context.Context) (map[string][]string, error) { return held.of(ctx, query.IDs) }
		}
		include := sessionsListing
		var gone []session.ListEntry
		if query.IncludeUnresponsive {
			include = append(slices.Clip(include), session.IncludeUnresponsive(), session.WithGone(&gone))
		}
		entries, err := listedSessions(registry, sessions, list, include...)
		if errors.Is(err, kvwatch.ErrRefilling) {
			writeListRefilling(w)
			return
		}
		if err != nil {
			writeJSONError(w, listenerwire.FaultStatus, err.Error())
			return
		}
		rolesOf, err := readRoles(r.Context())
		if err != nil {
			writeRolesUnread(w, err)
			return
		}
		result := make([]listenerwire.SessionInfo, 0, len(entries))
		scope, hold := edgeScopeOf(r, d.repositories), d.privateProjects.holdOf(r)
		unregistered, records := query.IncludeUnresponsive && scope == nil, d.known.Look()
		if unregistered && hold.mayHide() && errors.Is(records.Err(), kvwatch.ErrRefilling) {
			writeListRefilling(w)
			return
		}
		ctx, cancel := clock.WithShownTimeout(d.clk(), r.Context(), sendRequestBound(roleHolderReadTimeout))
		defer cancel()
		for _, entry := range entries {
			hidden, err := hold.hidesSessionScope(entry.SessionID, entryScope(entry.SessionEntry))
			if err != nil {
				writePrivateHoldError(w, err)
				return
			}
			if hidden || !strings.Contains(entry.Dir, query.Dir) || !strings.Contains(entry.Title, query.Title) {
				continue
			}
			shown, err := scope.showsConfirmed(ctx, sessions, entry.SessionID, entry.SessionEntry)
			if err != nil {
				writeBusUnavailable(w, err)
				return
			}
			if !shown {
				continue
			}
			roles, err := hold.roles(scope.roles(rolesOf[entry.SessionID]))
			if err != nil {
				privateProjectsUnknownRefusal().write(w)
				return
			}
			info := listedSessionInfo(registry, entry, roles)
			if info.Topics, err = hold.topics(entry.SessionID, scope.topics(entry.SessionID, info.Topics)); err != nil {
				privateProjectsUnknownRefusal().write(w)
				return
			}
			if !sessionSelected(query, entry) {
				continue
			}
			result = append(result, info)
		}
		if unregistered {
			if result, err = listedWithoutEntry(ctx, d, records, hold, rolesOf, query, gone, result); err != nil {
				writeListedWithoutEntryError(w, err)
				return
			}
		}
		if query.Limit > 0 {
			w.Header().Set(listenerwire.SessionsTotalHeader, strconv.Itoa(len(result)))
			result = result[:min(len(result), query.Limit)]
		}
		writeJSON(w, http.StatusOK, result)
	}
}

const sessionRegistrationView = "registration"

func writeSessionRegistration(ctx context.Context, w http.ResponseWriter, r *http.Request, d *listenerDeps, sessionID string) {
	found, err := bucketSessionEntry(ctx, d.clk(), d.sessions, sessionID, sendRequestBound(roleHolderReadTimeout))
	hidden, hideErr := edgeScopeOf(r, nil).hidesConfirmed(ctx, d.sessions, sessionID, found, err)
	switch {
	case errors.Is(err, bus.ErrRefused):
		writeBusUnavailable(w, err)
		return
	case hideErr != nil:
		writeBusUnavailable(w, hideErr)
		return
	case hidden:
		writeJSON(w, http.StatusNotFound, unknownSession(sessionID))
		return
	}
	hold := d.privateProjects.holdOf(r)
	sought, err := d.sought(hold, sessionID, found, session.Gone, err)
	entry := sought.entry
	_, needsList := sought.withAgent(legionEntryRead{}, hold)
	switch {
	case errors.Is(err, nats.ErrKeyNotFound) && needsList:
		privateProjectsUnknownRefusal().write(w)
	case errors.Is(err, nats.ErrKeyNotFound):
		writeJSON(w, http.StatusNotFound, sought.refusal(ctx, d.sessions, sessionID, hold))
	case err != nil:
		writeBusUnavailable(w, err)
	default:
		writeJSON(w, http.StatusOK, listenerwire.SessionRegistration{
			SessionID:        sessionID,
			State:            d.sessions.EntryState(entry),
			LastSeen:         entry.UpdatedAt,
			UpdatedAt:        entry.UpdatedAt,
			ClientInstanceID: entry.ClientInstanceID,
		})
	}
}

func writeLiveMoveRegistration(ctx context.Context, w http.ResponseWriter, r *http.Request, d *listenerDeps, sessionID string) {
	if d.dispatchPrincipal == "" || verifiedPrincipal(r) != d.dispatchPrincipal {
		writeJSONError(w, http.StatusForbidden, "only Dispatch can read a session's live move registration")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	registration, missing, err := liveMoveRegistration(ctx, d, d.privateProjects.holdOf(r), sessionID)
	writeMoveRead(w, registration, missing, err)
}

type moveReadMissing struct {
	text   string
	body   any
	status int
}

func missingMoveRead(text string) *moveReadMissing {
	return &moveReadMissing{text: text, body: listenerwire.APIError{Error: text}}
}

func missingLiveSession(ctx context.Context, d *listenerDeps, hold *privateHold, sessionID string, entry session.SessionEntry, state session.State) *moveReadMissing {
	refusal := noLiveSession(ctx, d.sessions, hold, sessionID, entry, state)
	return &moveReadMissing{text: refusal.Error, body: refusal}
}

func writeMoveRead(w http.ResponseWriter, answer any, missing *moveReadMissing, err error) {
	switch {
	case err != nil:
		writeBusUnavailable(w, err)
	case missing != nil && missing.status != 0:
		writeJSON(w, missing.status, missing.body)
	case missing != nil:
		writeJSON(w, http.StatusNotFound, missing.body)
	default:
		writeJSON(w, http.StatusOK, answer)
	}
}

func liveMoveRegistration(ctx context.Context, d *listenerDeps, hold *privateHold, sessionID string) (listenerwire.LiveMoveRegistration, *moveReadMissing, error) {
	var none listenerwire.LiveMoveRegistration
	entry, err := bucketSessionEntry(ctx, d.clk(), d.sessions, sessionID, sendRequestBound(roleHolderReadTimeout))
	switch {
	case errors.Is(err, bus.ErrRefused):
		return none, nil, err
	case errors.Is(err, nats.ErrKeyNotFound):
		return none, missingLiveSession(ctx, d, hold, sessionID, entry, session.Gone), nil
	case err != nil:
		return none, nil, err
	}
	if state := d.sessions.EntryState(entry); state != session.Live {
		return none, missingLiveSession(ctx, d, hold, sessionID, entry, state), nil
	}
	known, found, err := d.known.Read(ctx, sessionID)
	if err != nil {
		return none, nil, err
	}
	if !found || !known.PrincipalRecorded || known.Principal == "" {
		return none, missingMoveRead("no authenticated live move registration is recorded"), nil
	}
	return listenerwire.LiveMoveRegistration{
		SessionID: sessionID, KeyThumbprint: known.KeyThumbprint,
		ProofHash: known.ProofHash, RegistrationPrincipal: known.Principal,
	}, nil, nil
}

func writeStoppedMoveOwner(ctx context.Context, w http.ResponseWriter, r *http.Request, d *listenerDeps, sessionID string) {
	if d.dispatchPrincipal == "" || verifiedPrincipal(r) != d.dispatchPrincipal {
		writeJSONError(w, http.StatusForbidden, "only Dispatch can read a stopped session's move owner")
		return
	}
	owner, missing, err := stoppedMoveOwner(ctx, d, sessionID)
	if err == nil && missing == nil {
		w.Header().Set("Cache-Control", "no-store")
	}
	writeMoveRead(w, owner, missing, err)
}

func stoppedMoveOwner(ctx context.Context, d *listenerDeps, sessionID string) (listenerwire.StoppedMoveOwner, *moveReadMissing, error) {
	var none listenerwire.StoppedMoveOwner
	known, found, err := d.known.Read(ctx, sessionID)
	if err != nil {
		return none, nil, err
	}
	owner := listenerwire.StoppedMoveOwner{SessionID: sessionID}
	kind, name, tagged := strings.Cut(known.Principal, ":")
	switch {
	case !found || !known.PrincipalRecorded || !tagged || kind == "" ||
		strings.IndexFunc(kind, unicode.IsSpace) >= 0 || strings.TrimSpace(name) == "":
		return none, missingMoveRead("no authenticated stopped move owner is recorded"), nil
	case kind == "person":
		owner.Person = name
	case kind == "service":
		owner.NonPerson = true
	default:
		owner.Unsupported = true
	}
	if missing, err := stoppedMoveSession(ctx, d, sessionID); err != nil || missing != nil {
		return none, missing, err
	}
	return owner, nil, nil
}

func writeStoppedMoveRegistration(ctx context.Context, w http.ResponseWriter, r *http.Request, d *listenerDeps, sessionID string) {
	if d.dispatchPrincipal == "" || verifiedPrincipal(r) != d.dispatchPrincipal {
		writeJSONError(w, http.StatusForbidden, "only Dispatch can read a stopped session's move registration")
		return
	}
	registration, missing, err := stoppedMoveRegistration(ctx, d, sessionID)
	if err == nil && missing == nil {
		w.Header().Set("Cache-Control", "no-store")
	}
	writeMoveRead(w, registration, missing, err)
}

func stoppedMoveRegistration(ctx context.Context, d *listenerDeps, sessionID string) (listenerwire.StoppedMoveRegistration, *moveReadMissing, error) {
	var none listenerwire.StoppedMoveRegistration
	known, found, err := d.known.ReadMoveRegistration(ctx, sessionID)
	switch {
	case err != nil:
		return none, nil, err
	case !found || !known.PrincipalRecorded:
		return none, missingMoveRead("no stopped move registration is recorded"), nil
	case known.KeyThumbprint == "" && known.ProofHash != "":
		return none, nil, errors.New("a registration proof hash has no recorded key")
	}
	if missing, err := stoppedMoveSession(ctx, d, sessionID); err != nil || missing != nil {
		return none, missing, err
	}
	return listenerwire.StoppedMoveRegistration{
		SessionID: sessionID, Principal: known.Principal, KeyThumbprint: known.KeyThumbprint,
	}, nil, nil
}

// stoppedMoveSession reads whether sessionID still has a registration, since a stopped move read
// answers only for a session with none: one that has an entry, live, unresponsive or gone but not
// yet removed, is a 409 with the code listenerwire.CodeStillRegistered. Nil and nil mean the read
// may answer.
func stoppedMoveSession(ctx context.Context, d *listenerDeps, sessionID string) (*moveReadMissing, error) {
	_, err := bucketSessionEntry(ctx, d.clk(), d.sessions, sessionID, sendRequestBound(roleHolderReadTimeout))
	switch {
	case errors.Is(err, bus.ErrRefused):
		return nil, err
	case errors.Is(err, nats.ErrKeyNotFound):
		return nil, nil
	case err != nil:
		return nil, err
	}
	const text = "the session still has a registration"
	return &moveReadMissing{text: text, body: listenerwire.APIError{Code: listenerwire.CodeStillRegistered, Error: text}, status: http.StatusConflict}, nil
}

func writeUnshownSession(ctx context.Context, w http.ResponseWriter, scope *edgeScope, sessions *session.SessionRegistry, sessionID string, entry session.SessionEntry) (written bool) {
	shown, err := scope.showsConfirmed(ctx, sessions, sessionID, entry)
	if err != nil {
		writeBusUnavailable(w, err)
		return true
	}
	if !shown {
		writeJSON(w, http.StatusNotFound, unknownSession(sessionID))
		return true
	}
	return false
}

func writePrivateHoldError(w http.ResponseWriter, err error) {
	if errors.Is(err, errPrivateProjectsUnknown) {
		privateProjectsUnknownRefusal().write(w)
		return
	}
	writeBusUnavailable(w, err)
}

func writeHolderUnchecked(w http.ResponseWriter, logger *logging.Logger, role, holder string, err error) {
	var hidden *edgeHolderHidden
	if !errors.Is(err, errPrivateProjectsUnknown) && !errors.As(err, &hidden) {
		err = hideHolder(logger, "listener could not check whether a caller may see a role's holder; its answer names no holder", role, holder, "check whether the caller may see the holder of role "+role, err)
	}
	writePrivateHoldError(w, err)
}

func holderNamed(ctx context.Context, r *http.Request, d *listenerDeps, holderID string) (bool, error) {
	named, err := edgeScopeOf(r, nil).namesHolderConfirmed(ctx, d.sessions, holderID)
	if err != nil || !named || holderID == "" {
		return named, err
	}
	hidden, err := d.privateProjects.holdOf(r).hidesSession(d.sessions, d.known, holderID)
	return !hidden, err
}

func sessionEntryHandler(d *listenerDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		sessionID := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
		if sessionID == "" {
			writeJSONError(w, http.StatusBadRequest, "session_id is required", "session_id")
			return
		}
		if isTaskSubagentAddress(sessionID) {
			writeJSONError(w, http.StatusForbidden, "task subagent addresses have no session registry entry", "session_id")
			return
		}
		query := r.URL.Query()
		switch query.Get("view") {
		case sessionRegistrationView:
			ctx, cancel := clock.WithShownTimeout(d.clk(), r.Context(), listenerSendRequestBudget)
			defer cancel()
			writeSessionRegistration(ctx, w, r, d, sessionID)
			return
		case listenerwire.LiveMoveRegistrationView:
			ctx, cancel := clock.WithShownTimeout(d.clk(), r.Context(), listenerSendRequestBudget)
			defer cancel()
			writeLiveMoveRegistration(ctx, w, r, d, sessionID)
			return
		case listenerwire.StoppedMoveOwnerView:
			ctx, cancel := clock.WithShownTimeout(d.clk(), r.Context(), listenerSendRequestBudget)
			defer cancel()
			writeStoppedMoveOwner(ctx, w, r, d, sessionID)
			return
		case listenerwire.StoppedMoveRegistrationView:
			ctx, cancel := clock.WithShownTimeout(d.clk(), r.Context(), listenerSendRequestBudget)
			defer cancel()
			writeStoppedMoveRegistration(ctx, w, r, d, sessionID)
			return
		case "":
		default:
			writeJSONError(w, http.StatusBadRequest, "view must be "+sessionRegistrationView+
				", "+listenerwire.LiveMoveRegistrationView+", "+listenerwire.StoppedMoveOwnerView+" or "+listenerwire.StoppedMoveRegistrationView, "view")
			return
		}
		include := query.Get("include")
		asked := includes(include, string(session.Unresponsive)) || includes(include, sessionStateStopped)
		accept := sessionIsLive
		if asked {
			accept = notGone
		}
		ctx, cancel := clock.WithShownTimeout(d.clk(), r.Context(), listenerSendRequestBudget)
		defer cancel()
		found, foundState, err := d.shownSessionEntry(ctx, r, sessionID, sendRequestBound(roleHolderReadTimeout), accept)
		scope, hold := edgeScopeOf(r, d.repositories), d.privateProjects.holdOf(r)
		sought, err := d.sought(hold, sessionID, found, foundState, err)
		entry, state := sought.entry, sought.state
		switch {
		case errors.Is(err, bus.ErrRefused):
			writeBusUnavailable(w, err)
		case errors.Is(err, nats.ErrKeyNotFound):
			if scope == nil && asked && sought.recordErr != nil {
				writeBusUnavailable(w, sought.recordErr)
				return
			}
			stopped := includes(include, sessionStateStopped)
			recordFirst := scope == nil && asked && !hold.mayHide()
			if recordFirst && writeRecordedSession(ctx, w, d, hold, sessionID, entry, sought.known, sought.recorded, stopped) {
				return
			}
			if writeUnshownSession(ctx, w, scope, d.sessions, sessionID, entry) {
				return
			}
			read, handsOff := d.handoff.handsOffSession(ctx, sessionID, sought, hold)
			sought, needsList := sought.withAgent(read, hold)
			if needsList {
				privateProjectsUnknownRefusal().write(w)
				return
			}
			if scope == nil && asked && !recordFirst && writeRecordedSession(ctx, w, d, hold, sessionID, sought.entry, sought.known, sought.recorded, stopped) {
				return
			}
			refusal := sought.refusal(ctx, d.sessions, sessionID, hold)
			refusal.Handoff = handsOff
			writeJSON(w, http.StatusNotFound, refusal)
		case err != nil:
			writeBusUnavailable(w, err)
		default:
			if writeUnshownSession(ctx, w, scope, d.sessions, sessionID, entry) {
				return
			}
			info, err := sessionInfoFor(ctx, d.clk(), d.heldRoles().at(r), session.ListEntry{SessionID: sessionID, SessionEntry: entry, State: state})
			roles, rolesErr := hold.roles(scope.roles(info.Roles))
			topics, topicsErr := hold.topics(sessionID, scope.topics(sessionID, info.Topics))
			if holdErr := errors.Join(rolesErr, topicsErr); holdErr != nil {
				writePrivateHoldError(w, holdErr)
				return
			}
			info.Roles, info.Topics = roles, topics
			switch {
			case errors.Is(err, store.ErrMalformedInterest):
				writeInterestRecordUnreadable(w, sessionID, err)
			case errors.Is(err, bus.ErrRefused):
				d.registry.Logger().Warn("session answered with no topics: its interest record could not be read",
					slog.String("session_id", sessionID),
					slog.String("error", err.Error()),
				)
				writeJSON(w, http.StatusOK, info)
			case err != nil:
				writeRolesUnread(w, err)
			default:
				writeJSON(w, http.StatusOK, info)
			}
		}
	}
}

func interestRowFor(ctx context.Context, sessions *session.SessionRegistry, hold *privateHold, item store.Interest) listenerwire.InterestRow {
	row := listenerwire.InterestRow{Interest: hold.shownRow(item).Wire()}
	entry, _ := sessions.Get(item.SessionID)
	row.LastSeen = lastSeenOf(ctx, sessions, hold, item.SessionID, entry)
	return row
}

type interestsUnshown struct{ err error }

func (e interestsUnshown) Error() string { return e.err.Error() }

func (e interestsUnshown) Unwrap() error { return e.err }

func listedInterests(ctx context.Context, registry *store.Registry, sessions *session.SessionRegistry, known *session.KnownSessions, hold *privateHold, subject string) ([]listenerwire.InterestRow, error) {
	items, err := registry.ListMatching(subject)
	if err != nil {
		return nil, err
	}
	rows, records := make([]listenerwire.InterestRow, 0, len(items)), known.Look()
	for _, item := range items {
		hidden, err := hold.hidesSessionIn(records, sessions, item.SessionID)
		if errors.Is(err, errRecordUnread) {
			continue
		}
		if err == nil && !hidden {
			item.Topics, err = hold.topics(item.SessionID, item.Topics)
		}
		if err != nil {
			return nil, interestsUnshown{err: err}
		}
		if hidden {
			continue
		}
		if subject != "" {
			item.Topics = store.MatchingTopics(item.Topics, subject)
			if len(item.Topics) == 0 {
				continue
			}
		}
		rows = append(rows, interestRowFor(ctx, sessions, hold, item))
	}
	return rows, nil
}

func adminInterestsHandler(clk clock.Timeouts, registry *store.Registry, sessions *session.SessionRegistry, repositories *edgeRepositories, removed func(ctx context.Context, sessionID string, rowChanged bool) error, logger *logging.Logger, checkCounters productionCheckCounters, private *privateProjects, known *session.KnownSessions, d *listenerDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sessionID := strings.TrimPrefix(r.URL.Path, "/v1/interests/")

		if refusal := edgeInterestReadRefusal(r, sessionID); refusal != nil && r.Method == http.MethodGet {
			refusal.write(w)
			return
		}
		var subject string
		if r.Method == http.MethodGet {
			subject = r.URL.Query().Get("subject")
		}
		if sessionID == "" {
			if r.Method != http.MethodGet {
				writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
				return
			}
			ctx, cancel := clock.WithShownTimeout(clk, r.Context(), listenerSendRequestBudget)
			defer cancel()
			rows, err := listedInterests(ctx, registry, sessions, known, private.holdOf(r), subject)
			var unshown interestsUnshown
			switch {
			case errors.Is(err, kvwatch.ErrRefilling):
				writeListRefilling(w)
			case errors.As(err, &unshown):
				writePrivateHoldError(w, unshown.err)
			case err != nil:
				writeJSONError(w, listenerwire.FaultStatus, err.Error())
			default:
				writeJSON(w, http.StatusOK, rows)
			}
			return
		}

		switch r.Method {
		case http.MethodGet:
			ctx, cancel := clock.WithShownTimeout(clk, r.Context(), listenerSendRequestBudget)
			defer cancel()
			hold := private.holdOf(r)
			hidden, err := hold.hidesNamed(sessions, known, sessionID)
			if err != nil {
				writePrivateHoldError(w, err)
				return
			}
			if hidden {
				writeJSONError(w, http.StatusNotFound, nats.ErrKeyNotFound.Error())
				return
			}
			item, err := registry.Get(ctx, sessionID)
			if errors.Is(err, nats.ErrKeyNotFound) {
				writeJSONError(w, http.StatusNotFound, err.Error())
				return
			}
			if errors.Is(err, store.ErrMalformedInterest) {
				writeInterestRecordUnreadable(w, sessionID, err)
				return
			}
			if err != nil {
				writeBusUnavailable(w, err)
				return
			}
			if item.Topics, err = hold.topics(sessionID, edgeScopeOf(r, repositories).topics(sessionID, item.Topics)); err != nil {
				privateProjectsUnknownRefusal().write(w)
				return
			}
			if subject != "" {
				item.Topics = store.MatchingTopics(item.Topics, subject)
			}
			writeJSON(w, http.StatusOK, interestRowFor(ctx, sessions, hold, item))
		case http.MethodDelete:
			if refusal := sessionNotBound(r, logger, sessionID); refusal != "" {
				writeJSONError(w, http.StatusForbidden, refusal, "session_id")
				return
			}
			ctx, cancel := clock.WithShownTimeout(clk, r.Context(), listenerSendRequestBudget)
			defer cancel()
			hidden, _, err := sessionMutationHidden(ctx, r, private, sessions, known, sessionID)
			if err != nil {
				writeSessionMutationError(ctx, w, err)
				return
			}
			if hidden {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			release := store.RoleReleaseAuthority{Force: true}
			if d != nil {
				projects, edge := heldProjects(r)
				release.Rule = requestRoleRule(projects, edge, private.holdOf(r))
				release.Elsewhere = d.roleReleaserFor(r, sessionID, "", true)
				defer d.lists.forget()
				if err := d.consumers.takeReturnBeforeRemoval(ctx, d, sessionID, nil); err != nil {
					writeStoreError(ctx, w, err, listenerwire.FaultStatus)
					return
				}
			}
			mutation := &interestMutation{sent: sentSeries(checkCounters.RecordWrites, "term", "interest_admin_delete")}
			removal, err := registry.Remove(ctx, sessionID, nil, release, mutation)
			if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
				if mutation.mayHaveWritten.Load() && !storeAnswer(err) && removed != nil {
					_ = removed(ctx, sessionID, true)
				}
				writeStoreError(ctx, w, err, listenerwire.FaultStatus)
				return
			}
			if removed != nil {
				if err := removed(ctx, sessionID, removalChangedRow(removal)); err != nil {
					writeStoreError(ctx, w, release.FailedAtRow(nil, err), http.StatusServiceUnavailable)
					return
				}
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	}
}

// roleSetHandler answers POST /v1/roles/set. Its store work - the claimant's registration, a soft
// claim's read of the role's holder and of that holder's session, and the claim itself
// (store.Registry.SetRoleWithPrevious) - runs within sendRequestBudget of the request's own
// context, timed on the route's clock (d.clk()), so a bus that does not answer is the
// bus-unavailable 503 with Retry-After: 1 inside the caller's attempt (writeStoreError). The
// store's own answers keep the answers they had: a held role is a 409, a refused key a 413 or 400,
// and an unreadable claim the 503 or 500 it was.
//
// A claim that carries if_claim_revision is conditional: it lands only while the role's claim
// record is still at that revision, the one GET /v1/roles/<role> reported as claim_revision, and
// 0 names a role with no record at all. A revision the bucket no longer holds - when the claim is
// read, or by the time its conditional write reaches the bucket - is a 409 of its own
// (store.ErrRoleClaimRevisionMismatch), naming the role, the revision the bucket does hold as
// claim_revision and its holder. No claim record is written, so the role keeps the holder the
// standing claim gave it; the claimant's own session registration is refreshed before any of
// this, as it is on every claim this route takes, conditional or not. It is how a scheduler
// turns a read of a role and the claim that
// follows into one decision, which neither last-claim-wins nor a soft claim can do.
//
// A soft claim that carries no if_claim_revision is conditional all the same, on a revision the
// route supplies rather than the caller: the revision of the claim record it made its decision
// on. The route decides on one read of that record and store.Registry.SetRoleWithPrevious writes
// against a second read of its own, both from the role bucket stream's leader, so without the
// precondition two processes of one session id claiming one unheld role at the same moment are
// both granted it. A record replaced in between is no answer to such a caller, which asked
// nothing about revisions, so the route reads the claim again, decides the whole thing again on
// what it then finds, and tries once; a second mismatch is the same 409 a stated revision gets. A
// claim that states its own if_claim_revision is never retried - that revision is the caller's
// own precondition - and a hard claim that states none is written with the revision of the
// record it read, read again and written again on a conflict until its request's budget ends
// (store.Registry.SetRoleWithPrevious), then answered 503 with nothing written: the last write
// still wins.
//
// A soft claim names the process making it (client_instance_id), and the claim it writes records
// that process as the role's holder. Where the role is already held under the claimant's own
// session id that is the whole decision, made on the standing claim and never on the session
// record (roleOwnSessionVerdict): the claim is granted at once where it names this very process,
// and otherwise only where nobody has answered for it inside the live window the registry runs
// with (store.Registry.ClaimRenewedWithin, over the window this listener's session registry
// judges a record's age by, session.SessionRegistry.Windows). A second process that resumed a
// live session's id is refused the 409 naming the holder, and reads the lookup to see which
// process holds the role; a request that states no instance, and a claim record that names none,
// both reach the renewal test rather than a case of their own, since an absent instance matches
// nothing. A renewal older than the window is read as the holder having stopped only while this
// listener can vouch for that: nothing but a registration renews a claim, and the claim record
// reads the same whether its holder stopped registering or this listener failed to renew it. So
// the claim is refused, naming the state and with nothing claimed, in three states. While the
// role claim view cannot be served (store.Registry.RoleViewErr) it is the bus-unavailable 503
// with Retry-After: 1 (writeBusUnavailable), as it is while the machine's shared record of failed
// renewals cannot be read. While the copy's last whole read of the role bucket is past its repair
// bound or none has completed (store.RoleClaimRepairReport.Err), and while a renewal of that
// role's claim for its holder failed inside the live window on this listener or on another pod of
// its machine (store.Registry.RenewalFailedFor, which says how long that record stands), it is the
// grant guard's own answer (writeGrantGuardRefusal), since the bus answered: the 409 a second
// process gets while the holder still answers for its claim, naming the claimant's own session id
// as the holder, with an error that opens with grantGuardPrefix and names the state. The claimant waits
// that 409 out as it waits out a standing claim of another process, though a refusal that
// outlasts claude-envoy's wait (ROLE_CLAIM_WAIT_MS, the live window and 10 s) still stops a
// Legion pane. Without them a listener whose renewals stopped landing would hand a live holder's
// role to the second process once the window passed. A claim from the process the standing claim
// names rests on no renewal and is granted through all three, since it is that holder re-claiming
// its own role after a listener restart. A hard claim reads no holder: it writes with the revision
// it read and lands as the last write, or answers 503 having written nothing.
//
// A claim that landed also hands the role over to its new holder (runTakenRoleDrain): it runs the
// passes of the role's takeover records, which copy what a previous holder did not read to the
// role's kept lanes. It then calls handOverKeptRole, which reads each lane before resolving the
// holder. An empty lane costs its stream reads but no resolution. Copies go to the current
// holder, even if another claim superseded this one. The handover runs in a goroutine with
// its own context, so the claim returns the same status and body without waiting for it.
// A try whose takeover record did not store writes no claim and answers 503
// (errTakeoverUnrecorded). When nothing answered the record's write (takeoverRecordUnanswered),
// that 503's error opens with busUnansweredPrefix, as the claim's own write the bus did not answer
// does (writeStoreError).
//
// A claim that landed and names a session other than its own as previous_session_id, soft or
// outright, writes that session's handover record first (claimHandover, publishHandover), whether
// or not that session still held the role: the role claim reaper frees a dead holder's claim, so
// the claim of the session that replaces it often reads no holder at all. The record's passes, the
// claim's own handover's first, copy the named session's unread messages - its direct messages to
// the claimant, its role messages of every role to that role's kept lane - while that session is
// not live (runTakeoverPass). A record that did not store is answered 503 with Retry-After: 1 and
// the code listenerwire.CodeHandoverUnrecorded (errHandoverUnrecorded): the claim stands, the
// role's lane is handed over, and the client's next claim writes the record. The record is
// written only when the claim's credential, the claimant's last registration and the named
// session's last registration name one principal, none equal to none (handoverRefusal): any other
// claim stands, writes no record, is answered 200 with a warning that no message of that session
// is handed over, and is logged at INFO naming the role and both sessions. Where the private rule
// hides the named session from the caller, or cannot judge it, a claim that is refused for what that
// session's record says is told that the handover is pending, and the claim sends the claimant the notice of a pending one, as for a session that no store
// knows (claimHandover). A notice that did not store is answered as a record that did not, and so are a
// role and two session ids too long together for the record's subject, also where such a claim writes none. A rule the listener
// could not read is answered the same 503 (errHandoverUnjudged), the claim standing. So a session
// cannot read another principal's messages by naming its session, and an agent session that names
// a person's session is refused by design. A previous_session_id no session consumer can be named
// for (bus.SessionConsumerName) names no session whose messages could be handed over, and is
// answered 400 before anything is written.
//
// A claim that landed over another session's claim of a Legion controller role narrows that
// session before it is answered (narrowFormerHolder), as an unsubscribe does: its known-session
// record is written from its stored row, which the claim took the role's topic off, and its
// consumer is filtered on that row again, which drops the role's controller notice lane now that
// the claim, read from the role bucket stream's leader, names the claimant (storedRowFilter). A
// notice published once the claim is answered reaches the new holder alone. What stays open: a
// notice published between the claim's write and that filter write still reaches the former
// holder. Everything after the claim's write - the claimant's topic merged again, the old holder's
// topic taken off its row, and the narrowing's round trips, up to nine in its first filter pass:
// the record's leader read, the row's leader read, a leader read of the record bucket's creation
// time and the record write (recordFollowedTopics), then, after the wait for the former holder's
// session lock (which a registration holds across its consumer call and its writes), the row read,
// a leader read of the lane's claim where the row still names the lane, the consumer's read and its
// update, and the row read again (storedFilterWrite) - runs inside this route's budget
// (sendRequestBudget), so that window ends, at the latest, 3.5 s after the request arrived.
// A narrowing that did not land by then is logged at WARN naming the role, the lane and both
// sessions, and the lane stays on the former holder's consumer until its next registration (a
// heartbeat, at most 90 s) or its relay's restart.
//
// The refresh of the claimant's registration can make its session live again, as a registration
// that returns a session does (subscribeHandler): a process that resumed a session claims its role
// before it registers, and once the refresh has written the entry, its registration reads the
// session as live already and starts no handover. So a claimant this listener's cache read as not
// live just before the refresh (session.SessionRegistry.Lookup, read as registerPass reads it) is
// handed the kept lane of each role the role claim copy names for it (store.Registry.RolesHeldBy),
// whatever this claim's answer: a claim refused the role held under its own session id by another
// process, by the grant guard, or for a read that did not answer starts no handover of its own,
// and the copies of the session's roles would otherwise wait for the sweep. The claimed role is
// handed over once: by the handover of a claim that landed, and otherwise only where the copy
// names it for the session. A copy that cannot be served names no role, which leaves the claim's
// own handover and the sweep. These handovers run as the claim's own does, each in a goroutine
// started once the answer is written.
//
// logger is registerV1Routes's own. Two decisions of this route are logged with it. A soft claim
// that takes a role from the predecessor it names because the claimant's entry or the
// predecessor's carries no client instance id, which is the one takeover the route cannot tell
// from a different client instance's, and so names both session ids. And a soft claim refused
// the role held under its own session id, whether its holder still answers for the claim or the
// grant guard refused, logged once with the role, that session id, the holder's client instance
// and the claimant's - and, for the guard, the arm that refused - so an operator sees a second
// process being held off rather than a bare 409.
func roleSetHandler(d *listenerDeps, machineID string, logger *logging.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var body listenerwire.RoleSetRequest
		if !decodeAPIBody(w, r, &body) {
			return
		}
		body.SessionID = strings.TrimSpace(body.SessionID)
		body.Role = strings.TrimSpace(body.Role)
		body.ClientInstanceID = strings.TrimSpace(body.ClientInstanceID)
		conditional := r.URL.Path == "/v1/roles/set-if-holder"
		if !conditional && len(body.IfHolderSessionID) != 0 {
			writeJSONError(w, http.StatusBadRequest, "if_holder_session_id requires the conditional role route", "if_holder_session_id")
			return
		}
		if len(body.IfHolderSessionID) != 0 {
			var holder string
			if err := json.Unmarshal(body.IfHolderSessionID, &holder); err != nil || strings.TrimSpace(string(body.IfHolderSessionID)) == "null" || strings.TrimSpace(holder) != body.SessionID {
				writeJSONError(w, http.StatusBadRequest, "if_holder_session_id must match session_id", "if_holder_session_id")
				return
			}
		}
		if conditional && body.IfClaimRevision != nil {
			writeJSONError(w, http.StatusBadRequest, "if_holder_session_id cannot be combined with if_claim_revision")
			return
		}
		if body.SessionID == "" {
			writeJSONError(w, http.StatusBadRequest, "session_id is required", "session_id")
			return
		}
		if refusal := sessionNotBound(r, logger, body.SessionID); refusal != "" {
			writeJSONError(w, http.StatusForbidden, refusal, "session_id")
			return
		}
		if body.Role == "" {
			writeJSONError(w, http.StatusBadRequest, "role is required", "role")
			return
		}
		claim, claimErr := contracts.RoleClaimOf(body.Role)
		if refusal := roles.ClaimRefusal(claim.Role); refusal != "" {
			writeJSONError(w, http.StatusBadRequest, refusal, "role")
			return
		}
		if refusal := edgeRoleRefusal(r, body.Role); refusal != nil {
			refusal.write(w)
			return
		}
		if refusal := d.privateProjects.holdOf(r).roleRefusal(body.Role); refusal != nil {
			refusal.write(w)
			return
		}
		if claimErr != nil {
			writeJSONError(w, http.StatusBadRequest, claimErr.Error(), "role")
			return
		}
		replaced := strings.TrimSpace(body.PreviousSessionID)
		if replaced == body.SessionID {
			replaced = ""
		}
		if _, named := bus.SessionConsumerName(replaced); replaced != "" && !named {
			writeJSONError(w, http.StatusBadRequest, "previous_session_id must be valid UTF-8 and contain no dots, wildcards (* or >), slashes, backslashes, whitespace, or control characters", "previous_session_id")
			return
		}
		var roleWarning string
		body.Role, roleWarning = d.registry.ClaimedRole(body.Role)
		ctx, cancel := clock.WithShownTimeout(d.clk(), r.Context(), listenerSendRequestBudget)
		defer cancel()
		entry, err := d.sessions.Get(body.SessionID)
		if errors.Is(err, nats.ErrKeyNotFound) {
			readCtx, cancelRead := clock.WithShownTimeout(d.clk(), ctx, sendRequestBound(roleHolderReadTimeout))
			entry, err = d.sessions.RefreshFromLeader(readCtx, body.SessionID)
			cancelRead()
		}
		switch {
		case errors.Is(err, bus.ErrRefused):
			writeStoreError(ctx, w, err, http.StatusBadRequest)
			return
		case errors.Is(err, nats.ErrKeyNotFound):
			writeJSONError(w, http.StatusNotFound, "session is not registered")
			return
		case err != nil:
			writeStoreError(ctx, w, fmt.Errorf("read session registration: %w", err), http.StatusServiceUnavailable)
			return
		}
		hidden, authority, err := roleClaimHidden(ctx, r, d, body.SessionID)
		if err != nil {
			writeSessionMutationError(ctx, w, err)
			return
		}
		if hidden {
			writeJSONError(w, http.StatusNotFound, "session is not registered")
			return
		}
		side := d.sides.of(body.Role)
		var caller roleCaller
		if !side.listener() {
			if caller, err = d.callerFor(r, body.Role, side, body.SessionID, ""); err != nil {
				writeRoleActRefused(w, err, roleActClaim)
				return
			}
			if body.IfClaimRevision != nil {
				writeJSONError(w, http.StatusBadRequest, "if_claim_revision is not taken for a role that the role service serves: it numbers no claim", "if_claim_revision")
				return
			}
		}
		claimantInstanceID := body.ClientInstanceID
		_, before := d.sessions.Lookup(body.SessionID)
		d.admitClaimant(r, body.SessionID, false)
		// The registration is rewritten as self-subscribed through this listener from one read of
		// the stream leader's record, written at that read's revision
		// (session.SessionRegistry.PutClearingGap), so a write the server or another writer lands
		// in between is no write this one overwrites: it loses, and the next pass reads and decides
		// again. That read decides what is written. The session's own writer's record is written
		// back with only the machine, the self-subscription and the port changed and its UpdatedAt
		// stamped, so the newer host another listener stored is kept, and so is the client instance
		// id the registration carries: this write names none of its own. It keeps the record's
		// credential too: the claim may yet be refused, and only a claim that lands writes its own
		// (below, ClaimCredentialWithin). A record an earlier build wrote, naming no key, is written
		// back with no credential recorded, and the keys this build does not know are dropped, as it
		// may be another session's record the server copied here.
		// Any other - a record the server wrote, a copy of another key's, a marker or none - is
		// cleared to the machine and the self-subscription, with no credential recorded and its
		// UpdatedAt stamped: a RePublish could set its own session's title, a non-consumer delivery
		// that pauses its relay until the next registration, a display field or a gap mark, and none
		// of them is written back as the session's own registration. The port is written out because
		// no registration this build stores carries one (subscribeHandler refuses a registration that
		// names a serving port) and no delivery opens a connection to a session, so a renewed entry
		// still carrying the port an earlier build's listener stored would keep answering GET
		// /v1/sessions with it (listenerwire.SessionInfo.Port) for as long as the claims keep
		// refreshing the entry. One registration per session id is a non-goal, and a process that
		// wants a registration of its own registers (POST /v1/sessions/subscribe). A leader read that
		// did not answer is the bus-unavailable 503, so a hiccup never wipes a session's projects.
		//
		// registration is the registration the refresh left on the session's record, its machine,
		// admission token and registration time: the claim below is stamped at that time
		// (store.RoleClaimRequest.RegisteredAt says why), and its interest write names that machine,
		// so the session's entry and its interest row name the same listener.
		_, brokerToken := brokerCaller(r)
		prior, own, registration, err := d.refreshClaimant(ctx, body.SessionID, machineID, authority.rule)
		if err != nil {
			writeStoreError(ctx, w, fmt.Errorf("refresh role claimant registration: %w", err), http.StatusServiceUnavailable)
			return
		}
		d.consumers.resumeHeld(r, body.SessionID)
		registeredInstanceID := entry.ClientInstanceID
		if own {
			registeredInstanceID = prior.ClientInstanceID
		}
		// landed is set by a claim that landed, whose own handover hands the claimed role's lane
		// over, so the handovers of a claimant this refresh made live again leave that role out.
		// At the edge a claimant is handed the kept lanes of its token's projects' roles alone
		// (edgeScope.roles): a claim of another project's role, which the session's next
		// registration releases, hands it nothing.
		landed := false
		if before != session.Live {
			defer func() {
				held, _ := d.registry.RolesHeldBy(body.SessionID)
				held = edgeScopeOf(r, nil).roles(held)
				for _, role := range held {
					if !landed || role != body.Role {
						startHandover(*d.delivery, role, runKeptRoleDrain)
					}
				}
			}()
		}
		registration, refreshUnavailable, err := refreshedClaimAdmitted(ctx, r, d, body.SessionID, prior, registration)
		if err != nil {
			writeSessionMutationError(ctx, w, err)
			return
		}
		knownUnavailable := authority.unavailable || refreshUnavailable
		claimed := landedClaim{
			role: body.Role, session: body.SessionID, replaced: replaced, registration: registration,
			records: brokerToken || !own, roleWarning: roleWarning, knownUnavailable: knownUnavailable,
		}
		if side.service() {
			present := entry
			if own {
				present = prior
			}
			present.MachineID = registration.MachineID
			process := cmp.Or(claimantInstanceID, registeredInstanceID)
			landed = d.claimPassed(ctx, w, r, logger, caller, serviceClaim{
				role: body.Role, session: body.SessionID, process: process, replaced: replaced, soft: body.Soft, conditional: conditional,
			}, present, claimed)
			return
		}
		previous := ""
		if body.Soft {
			previous = strings.TrimSpace(body.PreviousSessionID)
		}
		liveWindow, _ := d.sessions.Windows()
		decideSoftClaim := func() (supersedable []string, claim store.RoleClaim, verdict roleSupersession, err error) {
			claim, err = d.registry.RoleClaimFromLeader(ctx, body.Role)
			if err != nil {
				return nil, store.RoleClaim{}, roleUnclaimed, fmt.Errorf("read role holder: %w", err)
			}
			holder := claim.HolderSessionID
			switch {
			case holder == "":
				return nil, claim, roleUnclaimed, nil
			case holder == body.SessionID:
				verdict, err = roleOwnSessionVerdict(ctx, d.registry, body.Role, claim, claimantInstanceID, liveWindow)
			default:
				claimantInstance := claimantInstanceID
				if claimantInstance == "" {
					claimantInstance = registeredInstanceID
				}
				verdict, err = roleSupersessionVerdict(ctx, d.clk(), d.sessions, holder, previous, claimantInstance)
			}
			if verdict == roleTakenFromHolder || verdict == roleTakenFromUnidentifiedPredecessor {
				supersedable = append(supersedable, holder)
			}
			return supersedable, claim, verdict, err
		}
		for attempt := 0; ; attempt++ {
			var supersedable []string
			var claim store.RoleClaim
			verdict := roleUnclaimed
			ifClaimRevision := body.IfClaimRevision
			if conditional {
				standing, readErr := d.registry.RoleClaimFromLeader(ctx, body.Role)
				if readErr != nil {
					if errors.Is(readErr, store.ErrMalformedRoleClaim) {
						writeRoleClaimUnreadable(w, body.Role, readErr)
					} else {
						writeStoreError(ctx, w, readErr, http.StatusServiceUnavailable)
					}
					return
				}
				if standing.HolderSessionID != "" && standing.HolderSessionID != body.SessionID && standing.HolderSessionID != replaced {
					d.answerRoleHeld(ctx, w, r, logger, &roleHeld{role: body.Role, holder: standing.HolderSessionID, epoch: standing.HolderEpoch(), condition: true})
					return
				}
				revision := standing.Revision
				ifClaimRevision = &revision
			}
			if body.Soft {
				var decideErr error
				supersedable, claim, verdict, decideErr = decideSoftClaim()
				switch {
				case verdict == roleHolderUnread:
					writeBusUnavailable(w, unresolvedHolder(logger, body.Role, decideErr))
					return
				case verdict == roleGrantGuarded:
					logger.Info("listener role claim refused: the grant guard cannot vouch that the process holding the role under this session id stopped renewing it",
						slog.String("role", body.Role),
						slog.String("session_id", body.SessionID),
						slog.String("holder_client_instance_id", claim.ClientInstanceID),
						slog.String("client_instance_id", claimantInstanceID),
						slog.String("arm", decideErr.Error()))
					writeGrantGuardRefusal(w, body.Role, claim.HolderSessionID, claim.HolderEpoch(), decideErr)
					return
				case errors.Is(decideErr, store.ErrMalformedRoleClaim):
					writeRoleClaimUnreadable(w, body.Role, decideErr)
					return
				case decideErr != nil:
					writeStoreError(ctx, w, decideErr, http.StatusServiceUnavailable)
					return
				}
				if ifClaimRevision == nil {
					decidedRevision := claim.Revision
					ifClaimRevision = &decidedRevision
				}
			}
			tries := &takeoverTries{cfg: *d.delivery, claimant: body.SessionID, role: body.Role}
			item, granted, err := d.registry.SetRoleWithPrevious(ctx, store.RoleClaimRequest{
				SessionID:         body.SessionID,
				MachineID:         registration.MachineID,
				ClientInstanceID:  claimantInstanceID,
				RegisteredAt:      registration.UpdatedAt,
				Role:              body.Role,
				PreviousSessionID: previous,
				Soft:              body.Soft,
				IfClaimRevision:   ifClaimRevision,
				Supersedable:      supersedable,
				BeforeTry:         tries.beforeTry,
				Sent:              sentSeries(d.checkCounters.RecordWrites, "term", "role_claim"),
			})
			recordFollowedTopics(ctx, d, body.SessionID, sentSeries(d.checkCounters.RecordWrites, "term", "role_claim"), false, logger)
			if err == nil && tries.replaced != "" {
				narrowFormerHolder(ctx, d, logger, body.Role, body.SessionID, tries.replaced)
			}
			if away, ok := awayOf(d.roleRuleOf(r).FailedAtRow(err, body.Role)); ok {
				writeRoleAway(w, away, roleActClaim)
				return
			}
			if errors.Is(err, store.ErrRoleClaimContended) || errors.Is(err, errTakeoverUnrecorded) {
				if errors.Is(err, errTakeoverUnrecorded) {
					warnTakeoverUnrecorded(logger, d.clk().Now(), body.Role, body.SessionID, err)
				}
				writeRoleClaimNotWritten(w, takeoverRefusalText(err, body.Role))
				return
			}
			var stale *store.ErrRoleClaimRevisionMismatch
			mismatch := errors.As(err, &stale)
			if mismatch && conditional && ctx.Err() == nil {
				continue
			}
			if mismatch && attempt == 0 && body.Soft && body.IfClaimRevision == nil {
				continue
			}
			switch verdict {
			case roleTakenFromUnidentifiedPredecessor:
				logger.Info("listener role taken from a live predecessor because one side carries no client instance id",
					slog.String("role", body.Role),
					slog.String("session_id", body.SessionID),
					slog.String("previous_session_id", claim.HolderSessionID))
			case roleHeldByAnotherProcess:
				logger.Info("listener role claim refused: the role is held under this session id by another process",
					slog.String("role", body.Role),
					slog.String("session_id", body.SessionID),
					slog.String("holder_client_instance_id", claim.ClientInstanceID),
					slog.String("client_instance_id", claimantInstanceID))
			}
			if mismatch {
				answer := map[string]any{
					"error":          err.Error(),
					"role":           stale.Role,
					"holder":         stale.Holder,
					"claim_revision": stale.Actual,
				}
				withHolderEpoch(answer, stale.HolderEpoch)
				if named, namedErr := holderNamed(ctx, r, d, stale.Holder); namedErr != nil {
					writeHolderUnchecked(w, logger, stale.Role, stale.Holder, namedErr)
					return
				} else if stale.Holder != "" && !named {
					answer = roleHeldElsewhere(stale.Role)
				}
				writeJSON(w, http.StatusConflict, answer)
				return
			}
			var held *store.ErrRoleHeld
			if errors.As(err, &held) {
				d.answerRoleHeld(ctx, w, r, logger, &roleHeld{role: held.Role, holder: held.Holder, epoch: held.HolderEpoch})
				return
			}
			var claimantRow *store.ClaimantRowError
			if errors.As(err, &claimantRow) {
				err = hideClaimant(logger, "listener role claim did not finish: the role's topic was not written on the claimant's interest record, or not taken back; its answer names no session",
					body.Role, body.SessionID, "write role "+body.Role+"'s claim", err)
			}
			if errors.Is(err, bus.ErrPublishDenied) {
				writeJSONError(w, http.StatusForbidden, fmt.Sprintf("%s: %s", listenerwire.PublishDeniedPrefix, err))
				return
			}
			if errors.Is(err, bus.ErrRefused) {
				status := http.StatusBadRequest
				if errors.Is(err, bus.ErrTooLarge) {
					status = http.StatusRequestEntityTooLarge
				}
				writeJSONError(w, status, err.Error())
				return
			}
			var notApplied *bus.GuardedWriteNotAppliedError
			if errors.As(err, &notApplied) || errors.Is(err, bus.ErrUnreadableSubject) || errors.Is(err, bus.ErrNoLeaderAnswer) || errors.Is(err, bus.ErrWriteUnknown) {
				writeRoleClaimNotWritten(w, fmt.Sprintf("%s: %s", busUnansweredPrefix, err))
				return
			}
			if err != nil {
				writeStoreError(ctx, w, err, listenerwire.FaultStatus)
				return
			}
			landed = true
			claimed.former, claimed.item, claimed.epoch, claimed.drains = tries.replaced, item, granted.HolderEpoch(), true
			d.answerLandedClaim(ctx, w, r, logger, claimed)
			return
		}
	}
}

func (d *listenerDeps) answerLandedClaim(ctx context.Context, w http.ResponseWriter, r *http.Request, logger *logging.Logger, claim landedClaim) {
	d.lists.forget()
	var unrecorded error
	if claim.records {
		unrecorded = d.recordClaimant(ctx, r, logger, claim.role, claim.session, claim.registration)
	}
	var handoverWarning string
	var handoverErr error
	if unrecorded == nil {
		handoverWarning, handoverErr = claimHandover(ctx, r, d, logger, claim.role, claim.replaced, claim.session, claim.former == claim.replaced)
	}
	if claim.drains {
		startHandover(*d.delivery, claim.role, runTakenRoleDrain)
	}
	if unrecorded != nil {
		writeStoreError(ctx, w, unrecorded, http.StatusServiceUnavailable)
		return
	}
	if handoverErr != nil {
		logger.Warn("listener role claim landed, but the handover of the session it replaces was not judged or its record or its notice did not store; the claim is answered 503 so its client claims again",
			slog.String("role", claim.role),
			slog.String("previous_session_id", claim.replaced),
			slog.String("session_id", claim.session),
			slog.String("error", handoverErr.Error()))
		w.Header().Set("Retry-After", "1")
		writeJSON(w, http.StatusServiceUnavailable, listenerwire.APIError{Error: handoverRefusalText(handoverErr, claim.role), Code: listenerwire.CodeHandoverUnrecorded})
		return
	}
	hold := d.privateProjects.holdOf(r)
	shownTopics := make([]string, 0, len(claim.item.Topics))
	for _, topic := range edgeScopeOf(r, d.repositories).topics(claim.session, claim.item.Topics) {
		if refused, err := hold.topicRefused(claim.session, topic); err == nil && !refused {
			shownTopics = append(shownTopics, topic)
		}
	}
	claim.item.Topics = shownTopics
	answer := roleSetResponse{Interest: hold.shownRow(claim.item), HolderEpoch: claim.epoch}
	if claim.roleWarning != "" {
		answer.Warnings = []string{claim.roleWarning}
	}
	if claim.knownUnavailable && !strings.Contains(handoverWarning, knownBucketNotOpenRefusal) {
		answer.Warnings = append(answer.Warnings, knownBucketNotOpenRefusal)
	}
	if handoverWarning != "" {
		answer.Warnings = append(answer.Warnings, handoverWarning)
	}
	writeJSON(w, http.StatusOK, answer)
}

// refreshClaimant is a role claim's refresh of sessionID's registration through this listener, of
// machine machineID (session.SessionRegistry.PutClearingGap). A listener whose NATS user holds no
// session-consumer grant relays no session (sessionRelays.wanted), so its refresh keeps the machine
// the record names (PutClearingGapKeepingMachine): moved here, the session's relay would stop where
// it runs and start nowhere until its next registration.
func (d *listenerDeps) refreshClaimant(ctx context.Context, sessionID, machineID string, rule *entryRule) (session.SessionEntry, bool, session.ClaimRegistration, error) {
	if d.consumers.configuredNoGrant() {
		return d.sessions.PutClearingGapKeepingMachine(ctx, sessionID, machineID, true, rule.checks()...)
	}
	return d.sessions.PutClearingGap(ctx, sessionID, machineID, true, rule.checks()...)
}

func (d *listenerDeps) recordClaimant(ctx context.Context, r *http.Request, logger *logging.Logger, role, sessionID string, registration session.ClaimRegistration) error {
	projects := registeringProjects(r)
	_, brokerToken := brokerCaller(r)
	claimed, err := d.sessions.ClaimCredentialWithin(ctx, sessionID, registration, projects, brokerToken)
	if err != nil {
		return hideClaimant(logger, "listener role claim landed, but the claimant's credential was not recorded; its answer names no session",
			role, sessionID, "the claim of role "+role+" stands, but the claimant's credential was not recorded", err)
	}
	if claimed.LaterClaimAt != 0 {
		logger.Warn("listener role claim landed, but a later claim of the session recorded its credential first; the session keeps the later claim's projects",
			slog.String("role", role), slog.String("session_id", sessionID),
			slog.Time("claimed_at", time.UnixMilli(registration.UpdatedAt)), slog.Time("later_claimed_at", time.UnixMilli(claimed.LaterClaimAt)))
	}
	if claimed.Recorded {
		d.admitClaimant(r, sessionID, true)
		d.consumers.resumeHeld(r, sessionID)
	}
	if !brokerToken {
		return nil
	}
	live := func(ctx context.Context) (session.SessionEntry, bool, error) {
		return d.sessions.StoredByWriter(ctx, sessionID)
	}
	if err := d.known.RecordClaimScopeWithin(ctx, sessionID, projects, registration, live, sentSeries(d.checkCounters.RecordWrites, "term", "role_claim")); err != nil {
		return hideClaimant(logger, "listener role claim landed, but the claimant's scope was not recorded on its known-session record; its answer names no session",
			role, sessionID, "the claim of role "+role+" stands, but the claimant's scope was not recorded on its known-session record", err)
	}
	return nil
}

func roleHeldElsewhere(role string) map[string]any {
	return map[string]any{"error": fmt.Sprintf("role %s is held by another session", role), "role": role}
}

// roleGetHandler answers GET /v1/roles/<role> with the role's live holder, its holder_state and
// its last_seen. It resolves the holder (roles.ResolveHolder, the one resolution)
// within sendRequestBudget of the request's own context, as
// a role send's first resolution through the publish route does, so a bus that does not answer is
// reported inside the caller's attempt. A holder past the live window is the 404
// roleLookupRefusal builds, naming its state and saying it released nothing: the role cannot
// be reached now, and the caller must be told so, but the claim behind it stands until the role
// reaper finds the holder gone. A claim record that cannot be decoded
// (store.ErrMalformedRoleClaim) is the publish route's 500 with no Retry-After
// (writeRoleClaimUnreadable): the bus answered it. Any other failure is a role store call that
// did not answer within its cap or that budget - the claim read or the holder's session read -
// and is answered as the publish route answers it (writeBusUnavailable): the 503 with
// Retry-After: 1 whose body begins busUnansweredPrefix and names the call, or the 413 and 400 a
// refused key gets. A holder's session read that did not answer names the role and no holder, and
// logger gets the holder and the read's error (unresolvedHolder).
//
// Both answers carry claim_revision, the role bucket revision of the claim record the resolution
// read: the revision the live holder's claim was read at on the 200, and on the 404 the revision
// of a lapsed holder's claim, which stands until the role reaper takes it, or 0 for a role no
// record claims. A scheduler reads it and hands it back as POST /v1/roles/set's
// if_claim_revision, so its claim is refused if the role moved in between.
//
// Both answers carry holder_epoch beside the holder they name, the holder epoch of that claim
// (store.RoleClaim.HolderEpoch), which a change of the role's holder raises. The key is left
// out where no holder is named and where the claim carries no epoch, one the build before the
// holder epoch granted and no renewal has bound. The claim is read from the role bucket stream's
// leader (leaderRoleClaims), as each resolution that must not read the claim from before a
// takeover reads it, and not with a direct get, which a copy one write behind the leader can
// answer: so a read that starts after Envoy answered a claim names that claim's holder and epoch.
//
// Both answers carry claimed_at beside holder_epoch, the moment of the grant that wrote that claim
// (store.RoleClaim.ClaimedAt) in milliseconds since 1970-01-01T00:00:00Z, the form of last_seen:
// no renewal changes it, so a reader of two answers tells a grant from a renewal. The key is left
// out where no holder is named, and for a claim whose record holds no grant time (a bare session
// id an earlier build stored).
//
// Both answers carry client_instance_id too, the process the claim names as its holder
// (store.RoleClaim.ClientInstanceID): on the 200 beside the live holder, and on the 404 beside a
// lapsed holder. It is how a client sees that a role is held under its own session id by another
// process, which is what POST /v1/roles/set refuses it for; that 409 is not widened, and a
// refused claimant reads this lookup. A claim that names no process - one an earlier build
// wrote, or one whose claimant stated none - leaves the field out on both answers, as the 404
// has always left it out (listenerwire.RoleRefusal.ClientInstanceID, omitempty): a client reads
// an absent field as "no other process holds this role" and an empty one as "another process
// does", so a 200 that wrote "" would send the holder of such a claim a soft claim it does not
// need and a 409 naming itself, until its next registration adopted the claim for its process.
//
// Both answers carry handed_back where the claim carries the hand-back mark
// (store.RoleClaim.HandedBack): the holder gave this role back through a release that could not
// free the claim, so no registration renews it any more and the role claim reaper frees the role
// once that renewal has lapsed, a live window and up to one reap interval later. The key is left
// out where the claim carries no mark, as
// client_instance_id is left out where it names no process, so a client reads an absent field as
// "this claim is still its holder's" rather than having to tell false from missing.
//
// The 404 carries answering where role is a Legion role token whose project last said that its
// daemon answers for its stopped agents (roleLookupRefusal), and leaves it out otherwise, as an
// edge listener, which hands nothing off, always does.
func roleGetHandler(d *listenerDeps, logger *logging.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/v1/roles/")
		if name == "" {
			writeJSONError(w, http.StatusBadRequest, "role is required", "role")
			return
		}
		if refusal := edgeRoleRefusal(r, name); refusal != nil {
			refusal.write(w)
			return
		}
		if refusal := d.privateProjects.holdOf(r).roleRefusal(name); refusal != nil {
			refusal.write(w)
			return
		}
		role, _ := d.registry.ReadRole(name, roles.Valid)
		ctx, cancel := clock.WithShownTimeout(d.clk(), r.Context(), listenerSendRequestBudget)
		defer cancel()
		scope := edgeScopeOf(r, nil)
		result, err := d.lookUpRole(ctx, r, role)
		if errors.Is(err, store.ErrMalformedRoleClaim) {
			writeRoleClaimUnreadable(w, role, err)
			return
		}
		if _, ok := writeRoleActRefused(w, err, roleActOther); ok {
			return
		}
		if err != nil {
			writeBusUnavailable(w, unresolvedHolder(logger, role, err))
			return
		}
		confirmed, confErr := scope.holderConfirmed(ctx, d.sessions, result)
		if confErr != nil {
			writeBusUnavailable(w, confErr)
			return
		}
		result, err = d.privateProjects.holdOf(r).shownHolder(d.sessions, d.known, confirmed)
		if err != nil {
			writeHolderUnchecked(w, logger, role, confirmed.Holder, err)
			return
		}
		if result.State != roles.Live {
			writeJSON(w, http.StatusNotFound, roleLookupRefusal(ctx, d, role, result))
			return
		}
		writeJSON(w, http.StatusOK, listenerwire.RoleHolder{
			Capabilities:     append([]string{}, result.Entry.Capabilities...),
			ClaimRevision:    result.ClaimRevision,
			ClaimedAt:        result.HolderClaimedAt,
			ClientInstanceID: result.HolderClientInstanceID,
			Dir:              result.Entry.Dir,
			HandedBack:       result.HolderHandedBack,
			Holder:           result.Holder,
			HolderEpoch:      result.HolderEpoch,
			HolderState:      result.HolderState,
			Host:             result.Entry.HostOrMachine(),
			LastSeen:         &result.LastSeen,
			MachineID:        result.Entry.MachineID,
			Role:             role,
			Title:            result.Entry.Title,
		})
	}
}

func (d *listenerDeps) streamInspector() streamInfoLookup {
	if d.streamInfo != nil {
		return d.streamInfo
	}
	return d.client.JS()
}

func streamInfoWithin(ctx context.Context, inspector streamInfoLookup, streamName, subjectsFilter string) (*nats.StreamInfo, error) {
	type result struct {
		info *nats.StreamInfo
		err  error
	}
	resultCh := make(chan result, 1)
	go func() {
		info, err := inspector.StreamInfo(
			streamName,
			&nats.StreamInfoRequest{SubjectsFilter: subjectsFilter},
			nats.Context(ctx),
		)
		eventline.APIError("streamInfoWithin", "STREAM.INFO", err)
		resultCh <- result{info: info, err: err}
	}()
	select {
	case result := <-resultCh:
		return result.info, result.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type githubRepositoryTopic struct {
	owner       string
	name        []string
	repo        string
	spelled     string
	kindFollows bool
	rest        []string
}

func (g githubRepositoryTopic) repositoryKey() string {
	return g.owner + "\x00" + g.repo
}

func parseGithubRepositoryTopic(topic string) (githubRepositoryTopic, bool) {
	const githubTopicPrefix = "notifications.github."
	remainder, ok := strings.CutPrefix(topic, githubTopicPrefix)
	if !ok {
		return githubRepositoryTopic{}, false
	}
	parts := strings.Split(remainder, ".")
	if len(parts) < 3 || parts[0] == "" {
		return githubRepositoryTopic{}, false
	}
	end := 2
	for end < len(parts) && parts[end] != "*" && parts[end] != ">" && !githubKindAt(parts, end) {
		end++
	}
	repo := strings.Join(parts[1:end], "_")
	if repo == "" {
		return githubRepositoryTopic{}, false
	}
	return githubRepositoryTopic{
		owner:       parts[0],
		name:        parts[1:end],
		repo:        repo,
		spelled:     githubTopicPrefix + strings.Join(append([]string{parts[0], repo}, parts[end:]...), "."),
		kindFollows: end < len(parts) && githubKindAt(parts, end),
		rest:        parts[end:],
	}, true
}

// githubKindAt reports whether parts[at] is the topic's kind: a GitHub topic kind, where a kind that
// ends its subject (readiness, body) is one only as the topic's last token, so that a repository
// name with such a word after a dot (docs.body) is read as one name.
func githubKindAt(parts []string, at int) bool {
	if githubKindEndsTopic(parts[at]) {
		return at == len(parts)-1
	}
	return slices.Contains(contracts.GithubTopicKinds, parts[at])
}

func githubKindEndsTopic(kind string) bool {
	return kind == contracts.GithubReadinessKind || kind == contracts.GithubBodyKind
}

func (g githubRepositoryTopic) lifecycleOnly() bool {
	return len(g.name) == 1 && len(g.rest) == 2 && g.rest[0] == "pr" && g.rest[1] != "" &&
		strings.Trim(g.rest[1], "0123456789") == ""
}

func subjectMatches(pattern, subject string) bool {
	want, got := strings.Split(pattern, "."), strings.Split(subject, ".")
	for i, token := range want {
		if token == ">" {
			return i == len(want)-1 && len(got) > i
		}
		if i >= len(got) || (token != "*" && token != got[i]) {
			return false
		}
	}
	return len(want) == len(got)
}

func lifecycleOnlyWarning(parsed githubRepositoryTopic, topic string, topics []string) string {
	if !parsed.lifecycleOnly() {
		return ""
	}
	review := topic + ".review"
	if slices.ContainsFunc(topics, func(other string) bool { return subjectMatches(other, review) }) {
		return ""
	}
	return fmt.Sprintf("%s carries only the pull request's own events (opened, synchronize, closed and its other actions): subscribe to %s.> for its reviews, comments, mentions and checks as well", topic, topic)
}

func (g githubRepositoryTopic) warning(topic string) string {
	switch {
	case len(g.name) == 1:
		return ""
	case g.kindFollows || slices.Contains(g.name, ""):
		return fmt.Sprintf(`%s spells a repository name with a dot, and GitHub topics write each dot in a name as "_": subscribe to %s`, topic, g.spelled)
	case githubKindEndsTopic(g.name[1]):
		return fmt.Sprintf(`%s: %q is a kind only as a topic's last token, as in notifications.github.%s.%s.%s, and a dot in a repository name is written "_"`,
			topic, g.name[1], g.owner, g.name[0], g.name[1])
	default:
		return fmt.Sprintf(`%s: %q after %s/%s is not a GitHub topic kind (%s), and a dot in a repository name is written "_"`,
			topic, g.name[1], g.owner, g.name[0], strings.Join(contracts.GithubTopicKinds, ", "))
	}
}

func unwiredRepositoryWarning(ctx context.Context, d *listenerDeps, topic string, logger *logging.Logger) string {
	parsed, ok := parseGithubRepositoryTopic(topic)
	if !ok {
		return ""
	}
	owner, repo := parsed.owner, parsed.repo
	if strings.ContainsAny(owner, "*>") || strings.ContainsAny(repo, "*>") {
		logger.Warn("listener ignored GitHub repository topic with wildcard segment", slog.String("topic", topic))
		return ""
	}
	warning, err := d.repositoryWarnings.warning(ctx, d.clk(), parsed.repositoryKey(), func(lookupCtx context.Context) (string, error) {
		streamName := d.streamName
		if streamName == "" {
			streamName = bus.Stream
		}
		subjectsFilter := "notifications.github." + owner + "." + repo + ".>"
		info, err := streamInfoWithin(lookupCtx, d.streamInspector(), streamName, subjectsFilter)
		if err != nil {
			logger.Warn("listener stream info failed",
				slog.String("stream", streamName),
				slog.String("subjects_filter", subjectsFilter),
				slog.String("error", err.Error()))
			return "", err
		}
		if info == nil || len(info.State.Subjects) == 0 {
			return fmt.Sprintf("no GitHub event for %s/%s in the stream's retention window; is the App installed there?", owner, repo), nil
		}
		return "", nil
	})
	if err != nil {
		return fmt.Sprintf("could not verify GitHub wiring for %s/%s: %v", owner, repo, err)
	}
	return warning
}

// uncapturedTopics is the set of a registration's requested topics it warns about: each
// notification topic no stream subject captures that is no role lane (bus.Client.ReachesNoSession).
// Neither the row nor the session's consumer filter (sessionConsumerFilter, bus.CanFilterOn) turns
// on this answer: a subject a later build adds captures such a topic from then on, and a topic out
// of the filter when it does would lose what the stream stores on it before the next registration
// took it in, since the consumer moves past a message its filter does not match as soon as it
// looks for its next one. So a judgement that is wrong costs a warning and loses nothing. A topic
// this build stores is no such topic while the deployed stream does not capture it, as during a
// hub move's quiesce: the stream stores it again once the narrowing ends, and the session's
// consumer then delivers it. What the row and the filter do leave out is a topic the session's
// consumer filter cannot follow as the row spells it (planWithoutLeftOut).
// It is asked once per topic, here, and the answer carries to the warning each such topic earns
// (listenerwire.UncapturedTopicWarning) — the warning a topic in this set earns only when the
// private rule has nothing to say about it, since a wildcard such as notifications.> is both, and
// what it earns is the private warning (subscribeHandler).
//
// It judges the topics on m.stream, under one ask taken here (bus.Client.AskDeployedSubjects): a
// topic m.stream's last read of the deployed subjects does not capture is named once a read of
// them that started after the ask agrees (bus.SubjectsAsk.Uncaptured), so a registration during a
// roll is not told that a topic on a subject the newer build's start added a moment ago reaches
// nothing. A read that cannot be made - no connection, ctx ending first, a read that fails - names
// no topic. A NATS user that may not read the stream is judged on the subjects m.stream holds,
// which are all it will ever have. Its one caller runs after the registration was stored, which a
// nil m refuses (consumerFor), and a nil m.stream judges the subjects this build compiles.
//
// The sentence is written once, as uncapturedTopicWarning in packages/contracts, which
// scripts/gen-go.ts emits as listenerwire.UncapturedTopicWarning. The plugins read it whole: a
// plugin hides the warning of a topic its caller did not name only when the warning is this exact
// text for that topic and the answer's session_id (warningsForNamedTopics in
// @legion/envoy-client), so the warning is built with body.SessionID, the id the answer carries.
func (m *sessionDelivery) uncapturedTopics(ctx context.Context, requested []string) map[string]struct{} {
	ask := m.stream.AskDeployedSubjects()
	uncaptured := make(map[string]struct{})
	for _, topic := range requested {
		if m.stream.ReachesNoSession(topic) && ask.Uncaptured(ctx, topic) {
			uncaptured[topic] = struct{}{}
		}
	}
	return uncaptured
}

func planWithoutLeftOut(sessionID string, plan store.InterestPlan) (store.InterestPlan, []filterLeftOut) {
	leftOut := sessionFilterLeftOut(sessionID, plan.Topics)
	if len(leftOut) == 0 {
		return plan, nil
	}
	plan.LeftOut = make([]string, 0, len(leftOut))
	for _, left := range leftOut {
		plan.LeftOut = append(plan.LeftOut, left.topic)
	}
	plan.Topics = slices.DeleteFunc(slices.Clone(plan.Topics), func(topic string) bool { return slices.Contains(plan.LeftOut, topic) })
	return plan, leftOut
}

func plannedOut(sessionID, topic string, plan store.InterestPlan) bool {
	return bus.ReachesPrivateStreamSubject(sessionID, topic, plan.Roles) || slices.Contains(plan.LeftOut, topic)
}

// registrationPlanAttempts bounds the plans one registration makes. Each conflict or no-op write
// means another writer stored the session's row between a plan and its write, which only an
// unsubscribe, a role claim or another registration of the same session does; three attempts
// cover a burst of those and still end, rather than letting one session's registration spin
// against a writer that keeps winning. Past them the registration is answered the
// bus-unavailable 503 and the plugin's next heartbeat registers again. The session's entry is
// stored by then where a pass found the row without a topic only after it had written the entry.
const registrationPlanAttempts = 3

type registeredSession struct {
	entry         session.SessionEntry
	entryRevision uint64
	rowRevision   uint64
	wroteRow      bool
	repairSettled bool
	unchanged     bool
	uncaptured    map[string]struct{}
	row           store.Interest
	plan          store.InterestPlan
	delivery      sessionDeliveryOutcome
	registeredAt  int64
	dropped       []string
	epochChanged  bool
	returning     bool
	rescoped      bool
	leftOut       []filterLeftOut
}

type sessionEntryWriteError struct {
	cause error
}

func (e *sessionEntryWriteError) Error() string {
	return fmt.Sprintf("write the session's entry: %v", e.cause)
}

func (e *sessionEntryWriteError) Unwrap() error { return e.cause }

// registerSession plans the session's interest row, filters its consumer on that plan and writes
// it, until the topics the consumer was filtered on are the topics the row holds
// (store.InterestPlan). Three things can part them, and each is another writer storing this
// session's row. Two fall in the seconds the consumer call takes: the write is refused the
// revision its plan read (store.ErrInterestPlanConflict), or it finds the row already holds
// everything the plan would add and stores nothing, leaving a row wider than the filter. The third
// comes after the row's write: a refused registration of the session takes a topic out of the row,
// which the read of the row after the entry's write finds (rowKeeps). Each time it plans
// again from the row that is there, filters on that plan, and writes again. Answering 200 with
// the filter of an earlier plan would leave a topic the registration was answered 200 for out
// of the consumer until the session's next heartbeat, and every message published on it in that
// window undelivered.
//
// A pass that can give no consumer answers none, and that answer stands
// (sessionDelivery.register). The loop keeps the gap because
// only the pass that creates the consumer is told its start fell below the stream's first sequence
// or was clamped from past its end (bus.SessionConsumers.Ensure). A later pass finds the consumer
// already made and reports neither. A resume point naming another stream, or one of this stream
// past its end, is answered a gap on every pass, whether it creates the consumer or finds it, and
// so is a resume point below the stream's first sequence the session has not been told of
// (sessionDelivery.consumerFor).
// The flag starts false and is set by the answer of each pass that tells a gap, and never cleared.
// On the pass that answers, the gap that a lost topic leaves owed sets it too
// (gapNotices.owesTopicGap), and the loop puts it on that pass's answer, which is the answer this
// registration returns. The loop keeps it within this registration's passes alone: the session's
// next registration finds the consumer there and is told no gap unless the gap of a lost topic is
// owed, or its resume point names another stream, is past the stream's end, or has a next sequence
// below the first sequence and is not yet told. That point is told once: the answering pass's entry
// write records the point it told (session.SessionEntry.ToldResumeGap), and a registration with
// that point again is told none. A heartbeat this listener answers on its unchanged path takes no
// gap from a read of the stream (listenerDeps.registerUnchanged): one whose resume point names a
// stream other than the kept answer's takes this full path and is told the gap; one whose point's
// next sequence is below the stream's first sequence this listener holds, which the presence
// observer's read every presenceInterval keeps apart from registrations, and not yet told is told
// it there, once (sessionDelivery.heldResumeGap); and one whose point is past the end of the kept
// answer's stream is told gap false, since only a read of the stream can judge that point and the
// unchanged path judges no point by one (listenerwire.DeliveryAnswer.Gap).
//
// A registration this listener can give no consumer is refused, which the caller answers by
// name: a session is delivered to through its own consumer alone, so such a registration must
// leave no interest row and no session entry behind - the row would make the listener deliver to
// a session nothing reaches, and the entry would say a session is here that receives nothing.
// The consumer is created, or has its filter set to the topics about to be stored, before the
// registration answers, so a message published on a newly followed stored topic after the answer
// is the consumer's to deliver. That refusal is why the consumer call comes before the row and
// not after it: a row written first would outlive a registration the consumer call then refuses.
//
// Each pass runs under the session's consumer lock, and the pass that answers writes the
// session's entry and confirms its consumer under it too (registerPass). The error returned here
// is the plan's, the interest row's, that of its read after the entry's write, or the session
// entry's, the last as a sessionEntryWriteError with no registration beside it. It is also the
// error of a consumer call
// that brought no answer because NATS is reconnecting or its request was lost with the
// connection (deliveryRefusal.unanswered): the bus did not answer that call, as it does not
// answer store work in the same outage, and the route answers the two alike (writeStoreError).
//
// A registration that is not answered leaves the filter of its last pass on the session's
// consumer. Its entry is stored only where the row's read after the entry's write failed or showed
// a topic gone (rowKeeps). Else it leaves no entry of its own behind for the repair that judges
// that filter (sessionDelivery.confirmRegistered): the plan it filtered on may be one nothing
// stored - every plan outrun, the row written and the entry refused - while the registration that
// won the row was answered 200 for topics the filter leaves out. So every exit that answers no
// registration
// holds the filter to the row the bucket holds first (sessionDelivery.storedFilterWrite), on a
// context the client's own cannot cancel but this registration's store budget bounds, since the
// answer waits on it. One deferred settle behind an answered flag is what makes that true of
// every exit, an exit added later included. A registration refused before any consumer call was
// sent has set no filter and settles nothing (deliveryRefusal.filtered).
//
// notice is the registration's part in its session's gap count, which the caller settles with the
// answer (subscribeHandler, answerRegistration). move is its part in the session's machine mark,
// which the pass that writes the entry sets before that write where the previous entry named
// another machine id (registerPass), and the caller settles it with the answer as it does notice.
//
// ctx bounds the store work and the consumer calls alike (sendRequestBudget, from when the route
// took the request). projects is what the session's entry records of the token that made the
// registration (registeringProjects). hold is the edge's hold of the registration's topics, nil
// on every other listener: each plan, the first and every one made again after a conflict, is
// held to it before its filter or its row is written (edgeTopicHold.holdPlan), since each merges
// in the stored row, which another writer may have given a topic the session may not follow
// here.
//
// A store request whose connection was lost (bus.ErrRequestLostWithConnection) - the plan's read,
// or the row's or the entry's write, whose answer the loss took or which the pass made under the
// session's lock while the connection was down and so did not send (registerPass) - is no answer:
// the registration waits for the connection inside ctx's budget, holding nothing, since the pass
// that sent it released the session's lock, and plans again from the row the bucket holds
// (PlanInterestAfterConflict), which is the row such a write may have stored (registersAgain).
// Those passes are not counted against registrationPlanAttempts, which bounds the passes another
// writer's row outran.
func (d *listenerDeps) registerSession(
	ctx context.Context,
	budgetEnds time.Time,
	machineID string,
	body listenerwire.SubscribeRequest, planned []string, projects session.TokenProjects, brokerToken bool, narrowed int64,
	hold *edgeTopicHold,
	notice *registrationGap,
	move *registrationMove,
	logger *logging.Logger,
	admissionPrincipal, admissionKey string,
	asked sessionAsked,
	checks ...session.EntryCheck,
) (result registeredSession, refusal *deliveryRefusal, resultErr error) {
	gap, wasStopped, made := false, false, false
	var deliveryWarnings []string
	filtered := false
	answered := false
	mutation := &interestMutation{sent: sentSeries(d.checkCounters.FullRegistrationWrites, "bucket", "interests")}
	defer func() {
		result.wroteRow = mutation.mayHaveWritten.Load()
		if !answered && result.wroteRow {
			d.recordFailedRegistration(ctx, budgetEnds, body.SessionID, logger)
		}
	}()
	defer func() {
		if answered || !filtered {
			return
		}
		settleCtx, cancel := withoutCancel(ctx, d.clk(), budgetEnds)
		defer cancel()
		_ = d.consumers.storedFilterWrite(settleCtx, d.registry, d.sessions, body.SessionID, filterAfterUnansweredRegistration)
	}()
	tookStay, err := d.consumers.takeReturnAtRegistration(ctx, d, body.SessionID, asked)
	if err != nil {
		return registeredSession{}, nil, err
	}
	asked.tookStay = tookStay
	replanned := false
	asked.lastPass = &passPlace{}
	for attempt := 1; attempt <= registrationPlanAttempts; {
		plan := store.InterestPlan{}
		var dropped []string
		var err error
		if attempt == 1 && !replanned {
			plan, err = d.registry.PlanInterest(ctx, body.SessionID, planned)
		} else {
			plan, err = d.registry.PlanInterestAfterConflict(ctx, body.SessionID, planned)
		}
		if err == nil {
			plan, dropped, err = hold.holdPlan(ctx, plan)
		}
		if err != nil {
			if registersAgain(ctx, body.SessionID, err, logger) {
				replanned = true
				continue
			}
			return registeredSession{}, nil, err
		}
		var leftOut []filterLeftOut
		plan, leftOut = planWithoutLeftOut(body.SessionID, plan)
		registered, answeredPass, refusal, err := d.registerPass(ctx, budgetEnds, machineID, body, plan, projects, brokerToken, narrowed, notice, move, mutation, admissionPrincipal, admissionKey, asked, checks...)
		registered.dropped = dropped
		if refusal != nil {
			filtered = filtered || refusal.filtered
			if refusal.unanswered != nil {
				return registeredSession{}, nil, refusal.unanswered
			}
			return registeredSession{}, refusal, nil
		}
		filtered = true
		if registered.delivery.answer != nil && *registered.delivery.answer.Gap {
			gap = true
		}
		wasStopped = wasStopped || registered.delivery.wasStopped
		made = made || registered.delivery.made
		deliveryWarnings = append(deliveryWarnings, registered.delivery.warnings...)
		if answeredPass {
			if registered.delivery.answer != nil {
				gap = gap || d.consumers.gaps.owesTopicGap(body.SessionID)
				registered.delivery.answer.Gap = &gap
			}
			registered.delivery.warnings, registered.delivery.wasStopped, registered.delivery.made = deliveryWarnings, wasStopped, made
			registered.leftOut = leftOut
			answered = true
			return registered, nil, nil
		}
		switch {
		case err == nil:
			logger.Warn("listener plans the session's interest again: the row it stored is not the one it filtered on",
				slog.String("session_id", body.SessionID), slog.Int("plans", attempt))
			attempt++
		case errors.Is(err, store.ErrInterestPlanConflict):
			logger.Warn("listener plans the session's interest again: another writer stored the row",
				slog.String("session_id", body.SessionID), slog.Int("plans", attempt))
			attempt++
		default:
			logFilterLeftOutLimited(logger, &registrationLeftOutLogs, body.SessionID, leftOut, leftOutByRegistration)
			if registersAgain(ctx, body.SessionID, err, logger) {
				replanned = true
				continue
			}
			return registeredSession{}, nil, err
		}
	}
	return registeredSession{}, nil, fmt.Errorf("write %s's interest record: %w after %d plans",
		body.SessionID, store.ErrInterestPlanConflict, registrationPlanAttempts)
}

func (d *listenerDeps) recordFailedRegistration(ctx context.Context, budgetEnds time.Time, sessionID string, logger *logging.Logger) {
	completionCtx, cancel := withoutCancel(context.WithoutCancel(ctx), d.clk(), budgetEnds.Add(knownRecordWriteBound()))
	defer cancel()
	recordFollowedTopics(completionCtx, d, sessionID, sentSeries(d.checkCounters.FullRegistrationWrites, "bucket", "known_sessions"), true, logger)
}

func registersAgain(ctx context.Context, sessionID string, err error, logger *logging.Logger) bool {
	if !bus.Reconnected(ctx, err) {
		return false
	}
	logger.Warn("listener registers the session again: a store request lost its NATS connection, which is back",
		slog.String("session_id", sessionID), slog.String("error", err.Error()))
	return true
}

func withoutCancel(ctx context.Context, clk clock.Clock, budgetEnds time.Time) (context.Context, context.CancelFunc) {
	if deadline, ok := ctx.Deadline(); ok && deadline.Before(budgetEnds) {
		budgetEnds = deadline
	}
	detached, cancel := clk.WithDeadline(context.WithoutCancel(ctx), budgetEnds)
	shown, cancelShown := clock.WithShownDeadline(detached)
	return shown, func() {
		cancelShown()
		cancel()
	}
}

func (d *listenerDeps) registerPass(
	ctx context.Context,
	budgetEnds time.Time,
	machineID string,
	body listenerwire.SubscribeRequest, plan store.InterestPlan, projects session.TokenProjects, brokerToken bool, narrowed int64,
	notice *registrationGap,
	move *registrationMove,
	mutation *interestMutation,
	admissionPrincipal, admissionKey string,
	asked sessionAsked,
	checks ...session.EntryCheck,
) (registeredSession, bool, *deliveryRefusal, error) {
	var told *session.ToldResumePoint
	if previous, err := d.sessions.Get(body.SessionID); err == nil && !notice.recordedHere(previous.ToldResumeGap) {
		told = previous.ToldResumeGap
	}
	outcome, refusal, unlock := d.consumers.register(ctx, d, body, plan, told, asked)
	defer func() { unlock() }()
	wrote := false
	defer func() {
		if !wrote {
			d.consumers.unregistered(body.SessionID, outcome.look)
		}
	}()
	if refusal != nil {
		return registeredSession{}, false, refusal, nil
	}
	asked.lastPass.take(outcome)
	registered := registeredSession{plan: plan, delivery: outcome}
	locked := bus.WithLockHeld(ctx)
	row, revision, err := d.registry.UpsertPlanned(locked, store.Interest{
		SessionID: body.SessionID,
		MachineID: machineID,
		Dir:       body.Dir,
		Stay:      asked.tookStay,
	}, plan, mutation)
	if err != nil {
		return registered, false, nil, err
	}
	registered.row = row
	registered.rowRevision = revision
	if !slices.Equal(row.Topics, plan.Topics) {
		return registered, false, nil, nil
	}
	standing, before := d.sessions.Lookup(body.SessionID)
	registered.returning = before != session.Live
	registered.rescoped = !entryScope(standing).known || !sameProjects(projects.Received(), standing.TokenProjects().Received())
	if outcome.relayed() {
		previous, err := d.sessions.Get(body.SessionID)
		registered.epochChanged = err != nil || previous.Delivery != session.DeliveryConsumer || previous.Epoch != outcome.epoch
		if err == nil && previous.Delivery == session.DeliveryConsumer && previous.MachineID != machineID {
			move.marked()
		}
	}
	observeRegistrationBeforeEntryWrite(ctx, body.SessionID)
	entry := sessionEntryFromSubscribe(body, machineID, outcome, projects, brokerToken, session.SessionEntry{})
	entry.AdmissionToken, entry.NarrowedUntil = session.NewAdmissionToken(admissionPrincipal, admissionKey), narrowed
	if outcome.relayed() && outcome.consumerCreatedAt.IsZero() {
		entry.MarkConsumerUnconfirmed()
	}
	sent := sentSeries(d.checkCounters.FullRegistrationWrites, "bucket", "sessions")
	var written session.Written
	if restore, recorded, ok := notice.toldToRestore(outcome.toldResume); ok {
		entry.ToldResumeGap = restore
		written, err = d.sessions.PutSettingTold(locked, body.SessionID, entry, recorded, sent, checks...)
	} else {
		written, err = d.sessions.PutWithin(locked, body.SessionID, entry, sent, checks...)
	}
	if err != nil {
		return registeredSession{}, false, nil, &sessionEntryWriteError{cause: err}
	}
	wrote = true
	if d.consumers != nil {
		d.consumers.looks.registered(body.SessionID, written.Replaced, outcome.look)
	}
	d.consumers.settleReturn(body.SessionID)
	notice.recorded(outcome.toldResume, written.Revision)
	move.recorded()
	registered.entryRevision, registered.registeredAt = written.Revision, written.UpdatedAt
	if stored, revision, found := d.sessions.CachedWithRevision(body.SessionID); found && revision == written.Revision {
		registered.entry = stored
		if outcome.relayed() {
			outcome.answer.ConsumerStart = stored.ConsumerStart
		}
	}
	if outcome.relayed() {
		d.consumers.failed.forgetOwed(body.SessionID)
	}
	if outcome.relayed() && !outcome.creating {
		confirmCtx, cancel := withoutCancel(locked, d.clk(), budgetEnds)
		repair := d.consumers.confirmRegistered(confirmCtx, d, body.SessionID, repairFloor{seq: outcome.ackFloor, created: outcome.consumerCreatedAt}, &unlock)
		registered.repairSettled = repair.err == nil && repair.confirmed && repair.revision == registered.rowRevision
		cancel()
	}
	kept, err := d.rowKeeps(locked, row)
	return registered, kept, nil, err
}

func (d *listenerDeps) rowKeeps(ctx context.Context, row store.Interest) (bool, error) {
	stored, _, err := d.registry.FromLeader(ctx, row.SessionID)
	switch {
	case errors.Is(err, nats.ErrKeyNotFound), errors.Is(err, store.ErrMalformedInterest):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("read %s's interest record after its entry was written: %w", row.SessionID, err)
	}
	return !slices.ContainsFunc(row.Topics, func(topic string) bool { return !slices.Contains(stored.Topics, topic) }), nil
}

const outageReadShare = 4

func (d *listenerDeps) outageRead(ctx context.Context, budgetEnds time.Time) (context.Context, context.CancelFunc) {
	clk := d.clk()
	return clock.WithShownTimeout(clk, ctx, budgetEnds.Sub(clk.Now())/outageReadShare)
}

func (d *listenerDeps) registrationInOutage(ctx context.Context, logger *logging.Logger, sessionID string, budgetEnds time.Time) (copied, stored []string) {
	loading := d.registry.Servable() != nil
	copied = d.registry.CopiedRoles(sessionID)
	if loading {
		readCtx, cancel := d.outageRead(ctx, budgetEnds)
		defer cancel()
		registration, err := d.registry.ReadInterestFromLeader(readCtx, sessionID)
		if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
			logger.Warn("listener could not read a session's stored registration for the roles to renew through an outage, and its copy of the registrations is not complete",
				slog.String("session_id", sessionID), slog.String("error", err.Error()))
		}
		stored = registration.Roles()
	}
	return copied, stored
}

func rowNaming(roles []string) store.Interest {
	var row store.Interest
	for _, role := range roles {
		row.Topics = append(row.Topics, contracts.RoleTopicPrefix+role)
	}
	return row
}

func registrationContinues(caller ciphertoken.Caller, proof string) func(session.Admission) error {
	return func(held session.Admission) error {
		return registrationContinuity(held, caller, caller.KeyThumbprint, proof)
	}
}

func subscribeHandler(d *listenerDeps, machineID string, logger *logging.Logger) http.HandlerFunc {
	renewRoles := func(ctx context.Context, body listenerwire.SubscribeRequest, holds store.RoleRule, row store.Interest, registeredAt int64, level slog.Level, stated store.HolderStatement) store.RoleRenewal {
		mark := d.client.RenewalMark()
		renewal, err := d.registry.RenewRoleClaims(ctx, body.SessionID, strings.TrimSpace(body.ClientInstanceID), row, registeredAt, holds, stated)
		if err != nil && mark.AgainAfterRenewal(ctx, err) {
			renewal, err = d.registry.RenewRoleClaims(ctx, body.SessionID, strings.TrimSpace(body.ClientInstanceID), row, registeredAt, holds, stated.JudgedBy(renewal))
		}
		for _, dropped := range renewal.Dropped {
			logger.LogEvent(level, "registry dropped a role claim renewal a claim landed under",
				slog.String("role", dropped.Role), slog.String("session_id", body.SessionID),
				slog.String("client_instance_id", strings.TrimSpace(body.ClientInstanceID)),
				slog.Uint64("read_revision", dropped.ReadRevision))
		}
		for _, refused := range renewal.Superseded {
			if stated.Refused(refused.Role) {
				continue
			}
			logger.LogEvent(level, "registry refused a role claim renewal stating an older holder epoch than the claim's",
				slog.String("role", refused.Role), slog.String("session_id", body.SessionID),
				slog.String("client_instance_id", strings.TrimSpace(body.ClientInstanceID)),
				slog.Uint64("stated_holder_epoch", stated.Epoch(refused.Role)),
				slog.Uint64("holder_epoch", refused.HolderEpoch))
		}
		logger.LogEvent(slog.LevelDebug, "listener subscribe weighed the session's role claims",
			slog.String("session_id", body.SessionID),
			slog.Any("roles", renewal.Set),
			slog.Any("renewed", renewal.Renewed),
			slog.Any("superseded", renewal.SupersededRoles()))
		if err != nil {
			logger.Warn("listener subscribe left a role claim unrenewed",
				slog.String("session_id", body.SessionID),
				slog.String("error", err.Error()))
		}
		return renewal
	}
	registrationAnswer := func(ctx context.Context, body listenerwire.SubscribeRequest, requested []string, hold *edgeTopicHold, released []string, registered registeredSession, stated store.HolderStatement, statedNames map[string]string) (listenerwire.SubscribeResponse, map[string]struct{}, store.RoleRenewal) {
		item, plan, delivery := registered.row, registered.plan, registered.delivery
		uncaptured := registered.uncaptured
		if !registered.unchanged {
			uncaptured = d.consumers.uncapturedTopics(ctx, requested)
		}
		warnings := make([]string, 0)
		for _, topic := range requested {
			if bus.ReachesPrivateStreamSubject(body.SessionID, topic, plan.Roles) {
				warnings = append(warnings, fmt.Sprintf("%s was not registered: it reaches a private stream subject (another session's inbox, a failed-delivery lane, a session's list, the record of a refused message, or a Legion controller notice lane), and of those a session registers only its own agent subject, %s, and the notice lane of a project whose controller role it holds",
					topic, contracts.LegacyAgentSubject(body.SessionID)))
				continue
			}
			if slices.Contains(plan.LeftOut, topic) {
				continue
			}
			if _, named := uncaptured[topic]; named {
				warnings = append(warnings, listenerwire.UncapturedTopicWarning(topic, body.SessionID))
			}
		}
		for _, topic := range registered.dropped {
			warnings = append(warnings, hold.droppedWarning(topic))
		}
		if len(warnings) > 0 {
			logger.Warn("listener subscribe warned about private, uncaptured or edge-dropped topics of the registration",
				slog.String("session_id", body.SessionID), slog.Any("warnings", warnings))
		}
		for _, left := range registered.leftOut {
			warnings = append(warnings, left.warning(body.SessionID))
		}
		logFilterLeftOutLimited(logger, &registrationLeftOutLogs, body.SessionID, registered.leftOut, leftOutByRegistration)
		var stored []string
		for _, topic := range body.Topics {
			if !plannedOut(body.SessionID, topic, plan) {
				stored = append(stored, topic)
			}
		}
		warnings = append(warnings, d.registry.LegacyTopicWarnings(body.SessionID, stored)...)
		warnings = append(warnings, delivery.warnings...)
		if delivery.relayed() && (!delivery.creating || delivery.createLate) {
			d.consumers.relay.registered(body.SessionID, registered.epochChanged, delivery.heard, delivery.floor)
		}
		renewal := renewRoles(ctx, body, hold.roleRule(), registered.row, registered.registeredAt, registrationLogLevel(registered.unchanged), stated)
		for _, role := range released {
			warnings = append(warnings, hold.releasedRoleWarning(role))
		}
		if registered.returning || registered.rescoped {
			for _, role := range renewal.Set {
				startHandover(*d.delivery, role, runKeptRoleDrain)
			}
		}
		warningCtx, cancelWarnings := clock.WithShownTimeout(d.clk(), ctx, sendRequestBound(unwiredRepositoryWarningTimeout))
		defer cancelWarnings()
		warnedRepositories := make(map[string]struct{})
		for _, topic := range body.Topics {
			parsed, ok := parseGithubRepositoryTopic(topic)
			if !ok {
				continue
			}
			if warning := parsed.warning(topic); warning != "" {
				warnings = append(warnings, warning)
				continue
			}
			if warning := lifecycleOnlyWarning(parsed, topic, body.Topics); warning != "" {
				warnings = append(warnings, warning)
			}
			key := parsed.repositoryKey()
			if _, seen := warnedRepositories[key]; seen {
				continue
			}
			warnedRepositories[key] = struct{}{}
			if warning := unwiredRepositoryWarning(warningCtx, d, topic, logger); warning != "" {
				warnings = append(warnings, warning)
			}
		}
		return listenerwire.SubscribeResponse{Interest: item.Wire(), Warnings: warnings, Delivery: delivery.answer, RoleRefusals: roleEffectRefusals(renewal.SupersededRoles(), statedNames), SubagentDirect: true}, uncaptured, renewal
	}
	return func(w http.ResponseWriter, r *http.Request) {
		refusals := d.registrationRefusals
		if r.Method != http.MethodPost {
			refusals.writeError(w, r, refusal.Method, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var body listenerwire.SubscribeRequest
		if !decodeRegistrationBody(w, r, refusals, &body) {
			return
		}
		trimmed := strings.TrimSpace(body.SessionID)
		if len(trimmed) != len(body.SessionID) {
			trimmed = strings.Clone(trimmed)
		}
		body.SessionID = trimmed
		noteRegistrationBody(w, body)
		d.records.testHooks().registrationDecoded()
		if body.SessionID == "" {
			refusals.writeError(w, r, refusal.SessionIDMissing, http.StatusBadRequest, "session_id is required", "session_id")
			return
		}
		if isTaskSubagentAddress(body.SessionID) {
			refusals.writeError(w, r, refusal.SessionIDReserved, http.StatusBadRequest, "session_id uses the reserved task subagent prefix", "session_id")
			return
		}
		if unbound := sessionNotBound(r, logger, body.SessionID); unbound != "" {
			refusals.writeError(w, r, refusal.SessionNotBound, http.StatusForbidden, unbound, "session_id")
			return
		}
		d.initRegistrationMemory(machineID)
		accepted := false
		if d.consumers != nil {
			_, initialGeneration := d.consumers.registrations.get(body.SessionID)
			defer func() {
				if !accepted {
					d.consumers.registrations.forgetGeneration(body.SessionID, initialGeneration)
				}
			}()
		}
		unchanged := false
		if body.Port > 0 {
			refusals.writeError(w, r, refusal.Port, http.StatusBadRequest, "port is not supported: this listener delivers nothing to a session's port. Register with no port (port 0) and receive the session's messages from its own consumer (delivery.consumer).", "port")
			return
		}
		clk := d.clk()
		budgetEnds := clk.Now().Add(d.registrationBudgetOr())
		budget, cancelBudget := clk.WithDeadline(r.Context(), budgetEnds)
		defer cancelBudget()
		ctx, cancel := clock.WithShownDeadline(budget)
		defer cancel()
		hold := newEdgeTopicHold(r, d.repositories, d.privateProjects, body.SessionID, logger, clk, budgetEnds)
		if hold != nil {
			hold.checkCounters = d.checkCounters
			hold.presence = d.presence
		}
		projects := registeringProjects(r)
		caller, brokerToken := brokerCaller(r)
		principal := requestPrincipal(r)
		keyThumbprint := caller.KeyThumbprint
		presentedProof := body.RegistrationProof
		body.RegistrationProof = ""
		var moves []session.RegistrationMove
		if prior := caller.PriorRegistration; brokerToken && prior != nil {
			if !caller.PersonPod || caller.Person == "" || caller.SandboxUID == "" || caller.Session != body.SessionID ||
				keyThumbprint == "" || keyThumbprint == prior.KeyThumbprint {
				refusals.writeError(w, r, refusal.RegistrationMoveRefused, http.StatusForbidden, "a registration move requires the attested destination Sandbox and session")
				return
			}
			moves = []session.RegistrationMove{{
				PriorPrincipal: prior.Principal, PriorKey: prior.KeyThumbprint, SandboxUID: caller.SandboxUID,
			}}
		}
		continues := registrationContinues(caller, presentedProof)
		var held recordedAccess
		superseded := false
		judged := sync.OnceValue(func() error {
			held = readRecorded(ctx, d, hold, body.SessionID)
			admission, unnamed, err := d.known.JudgeRegistration(ctx, body.SessionID, principal, continues, moves...)
			superseded = d.storedUnderWay(held.entry, unnamed)
			unavailable := errors.Is(err, session.ErrKnownSessionsUnavailable)
			if err != nil && !unavailable {
				return err
			}
			rule := d.registrationRule(r, admission)
			if refusal := rule.checkRead(held.entry.Entry(), held.err); refusal != nil {
				return refusal
			}
			if rule != nil && held.err != nil && !unavailable {
				return fmt.Errorf("%w (%v)", errSessionHeld, held.err)
			}
			return err
		})
		refuseUnproven := func(err error) {
			if errors.Is(err, errRegistrationContinuity) {
				refusals.writeError(w, r, refusal.RegistrationNotProven, http.StatusForbidden, err.Error())
				return
			}
			if errors.Is(err, session.ErrRegistrationMoveMismatch) {
				refusals.writeError(w, r, refusal.RegistrationMoveRefused, http.StatusForbidden, err.Error())
				return
			}
			if errors.Is(err, errSessionEntryUnread) {
				logger.Error("listener could not read the session's entry, which says who may register the session; the registration is refused 503",
					slog.String("session_id", body.SessionID), slog.String("error", err.Error()))
				refusals.writeStoreError(ctx, w, r, refusal.RegistryUnavailable, err, http.StatusServiceUnavailable)
				return
			}
			line := "listener refused a registration whose principal it could not record first"
			if errors.Is(err, errSessionHeld) {
				line = "listener refused a registration of a session whose entry names another caller, with no known-session record to judge it by"
			}
			logger.Warn(line, slog.String("session_id", body.SessionID), slog.String("error", err.Error()))
			cause, code := refusal.KnownRecordUnreadable, listenerwire.CodeKnownRecordUnreadable
			if errors.Is(err, errPrivateProjectsUnknown) {
				cause, code = refusal.PrivateProjectsUnknown, listenerwire.CodePrivateProjectsUnknown
			}
			w.Header().Set("Retry-After", "1")
			refusals.writeJSON(w, r, cause, http.StatusServiceUnavailable, listenerwire.APIError{Code: code, Error: err.Error()})
		}
		var narrowed int64
		narrowOnce := sync.OnceValues(func() (kept []string, err error) {
			if err = judged(); err == nil && !superseded {
				kept, narrowed, superseded, err = narrowRecorded(ctx, d, body.SessionID, held, projects)
			}
			return kept, err
		})
		narrow := func() (kept []string, ok bool) {
			kept, err := narrowOnce()
			if err != nil {
				logger.Warn("listener could not hold a session to the projects the token of its registration names; the registration is answered 503 registration_repair_failed",
					slog.String("session_id", body.SessionID), slog.String("step", "narrow the session's recorded projects"), slog.String("error", err.Error()))
				registrationRepairRefusal().writeRegistration(w, r, refusals, refusal.RegistrationRepairFailed)
			}
			return kept, err == nil
		}
		if brokerToken && recordsBeyond(ctx, d, body.SessionID, projects.Named) {
			err := judged()
			if refusesCaller(err) {
				refuseUnproven(err)
				return
			}
			if err == nil {
				if _, ok := narrow(); !ok {
					return
				}
			}
		}
		present := presentEntry(body, machineID)
		epochs, statedNames := statedEpochs(body.HolderEpochs)
		stated := store.NewHolderStatement(epochs, holderShown(r, d, body.SessionID))
		rolesRenewed := false
		answerOutage := func(rule *entryRule, err error) {
			if superseded {
				hold.answerRepositoryOutage(w, r, refusals, err)
				return
			}
			var renewHeldRoles func(renewedAt int64)
			if !rolesRenewed {
				copied, stored := d.registrationInOutage(ctx, logger, body.SessionID, budgetEnds)
				cause := err
				if errors.Is(err, errPrivateProjectsUnknown) {
					cause = errPrivateProjectsUnknown
				}
				onlyStated := d.registry.RecordRenewalFailures(body.SessionID, cause, slices.Concat(copied, stored), epochs)
				beside := slices.Concat(stored, onlyStated)
				renewHeldRoles = func(renewedAt int64) {
					holds := hold.roleRule()
					first := renewRoles(ctx, body, holds, rowNaming(copied), renewedAt, slog.LevelInfo, stated.AdoptingNone()).Set
					if len(beside) == 0 {
						return
					}
					others := func(role string) (bool, error) {
						if _, weighed := slices.BinarySearch(first, role); weighed {
							return false, nil
						}
						return holds(role)
					}
					renewRoles(ctx, body, others, rowNaming(beside), renewedAt, slog.LevelInfo, stated.AdoptingNone().OnRecord(onlyStated))
				}
			}
			hold.renewThroughOutage(ctx, d.sessions, rule, present, renewHeldRoles)
			hold.answerRepositoryOutage(w, r, refusals, err)
		}
		topicRefusal, err := hold.refusal(ctx, body.Topics)
		if err == nil && topicRefusal == nil {
			err = epochs.JudgeableBy(hold.roleRule())
		}
		if err != nil {
			rule, authorityErr := registrationAuthorityInOutage(ctx, r, d, body.SessionID, presentedProof, budgetEnds, moves...)
			if refusesCaller(authorityErr) || errors.Is(authorityErr, session.ErrRegistrationMoveMismatch) {
				refuseUnproven(authorityErr)
				return
			}
			if authorityErr != nil {
				line := "listener could read neither the repositories of the session's projects nor who may register the session"
				if hold.private != nil {
					line = "listener could read neither which projects are private nor who may register the session"
				}
				logger.Warn(line,
					slog.String("session_id", body.SessionID), slog.Bool("own_token", brokerToken),
					slog.String("error", err.Error()), slog.String("authority_error", authorityErr.Error()))
				if !brokerToken {
					privateProjectsUnknownRefusal().writeRegistration(w, r, refusals, refusal.PrivateProjectsUnknown)
					return
				}
			}
			answerOutage(rule, err)
			return
		}
		if topicRefusal != nil {
			line := "edge listener refused a registration"
			attrs := []slog.Attr{slog.String("session_id", body.SessionID), slog.String("reason", topicRefusal.body.Reason), slog.Any("refused", topicRefusal.body.Refused)}
			if hold.private != nil {
				line = "listener refused a registration following a topic of a private project its token does not name"
			}
			err := judged()
			if err == nil && hold.private != nil {
				err = unboundRegistrationAuthority(ctx, r, d.sessions, body.SessionID)
			}
			tokenless := hold.private != nil && !brokerToken
			if err != nil && (tokenless || !errors.Is(err, session.ErrKnownSessionsUnavailable)) {
				refuseUnproven(err)
				return
			}
			if err == nil {
				kept, ok := narrow()
				if !ok {
					return
				}
				if kept != nil {
					attrs = append(attrs, slog.Any("narrowed_projects", kept))
				}
				if superseded {
					attrs = append(attrs, slog.Bool("superseded", true))
				} else if hold.private != nil {
					if refusal := dropRefusedStored(ctx, d, hold, held, body.SessionID, logger); refusal != nil {
						refusal(w, r, refusals)
						return
					}
				}
			}
			logger.Warn(line, attrs...)
			cause := refusal.TopicNotInProject
			if topicRefusal.body.Reason == refusal.RepositoryNotInProject.String() {
				cause = refusal.RepositoryNotInProject
			}
			topicRefusal.writeRegistration(w, r, refusals, cause)
			return
		}
		if d.consumers != nil {
			unlock, err := d.consumers.registrationLocks.lockWithin(ctx, body.SessionID)
			if err != nil {
				d.registry.RecordRenewalFailures(body.SessionID, err, d.registry.CopiedRoles(body.SessionID), nil)
				w.Header().Set("Retry-After", "1")
				refusals.writeJSON(w, r, refusal.StoreUnavailable, http.StatusServiceUnavailable,
					listenerwire.APIError{Code: listenerwire.CodeRegistrationLockHeld, Error: fmt.Sprintf("%s: %s", busUnansweredPrefix, err)})
				return
			}
			defer unlock()
		}
		var rule *entryRule
		var standing session.SessionEntry
		ruled := false
		judgeEntry := func(admission session.Admission, unavailable bool) (err error) {
			if ruled && !unavailable {
				return nil
			}
			ruled, rule = true, d.registrationRule(r, admission)
			standing, err = rule.checkRegistered(ctx, d.sessions, body.SessionID, unavailable)
			return err
		}
		countFull := sync.OnceFunc(func() { d.checkCounters.Registrations.Inc([2]string{"path", "full"}) })
		admission, err := bus.OnceMoreAfterRenewal(ctx, d.client, func() (session.Admission, error) {
			ruled = false
			return d.known.AdmitRegistration(ctx, body.SessionID, principal,
				sentSeries(d.checkCounters.FullRegistrationWrites, "bucket", "known_sessions"),
				func(held session.Admission) (session.StandingEntry, error) {
					if err := continues(held); err != nil {
						return nil, err
					}
					if err := judgeEntry(held, false); err != nil {
						return nil, err
					}
					countFull()
					return d.entryOf(body.SessionID, logger), nil
				}, moves...)
		})
		unavailable := errors.Is(err, session.ErrKnownSessionsUnavailable) &&
			(len(moves) == 0 || entryOwnedBy(ctx, d.sessions, body.SessionID, principal, keyThumbprint))
		if err == nil || unavailable {
			if refusal := judgeEntry(admission, unavailable); refusal != nil {
				err, unavailable = refusal, false
			}
		}
		if err != nil && !unavailable {
			refuseUnproven(err)
			return
		}
		superseded = false
		if err == nil && hold != nil && hold.private != nil && !brokerToken {
			if authorityErr := unboundRegistrationAuthority(ctx, r, d.sessions, body.SessionID); authorityErr != nil {
				refuseUnproven(authorityErr)
				return
			}
		}
		var released []string
		if unavailable && hold != nil && hold.private != nil {
			err = nil
			if !d.registrationEnded(standing) {
				err = entryAdmittedWithoutKnownSessions(hold.private, standing)
			}
			if err != nil {
				refuseUnproven(err)
				return
			}
		} else {
			released, err = hold.releaseRefusedRoles(ctx, d.registry)
		}
		defer func() {
			if hold != nil && hold.scanCause != nil {
				logger.LogEvent(registrationLogLevel(unchanged), "role registry fell back to a scan of the role bucket to release a session's claims of roles it may not hold; its claim view cannot be served",
					slog.String("session_id", body.SessionID), slog.String("reason", hold.scanCause.Error()))
			}
		}()
		if err != nil {
			logger.Warn("listener could not release a role claim of a project the session's token does not list; the registration is refused 503",
				slog.String("session_id", body.SessionID), slog.String("error", err.Error()))
			writeEdgeReleaseRefusal(ctx, w, r, refusals, err)
			return
		}
		defer d.admitHeld(r, body.SessionID)()
		asked := askedBy(caller, brokerToken, body.SessionID)
		asked.knownBefore = admission.KnewSession()
		requested := append(slices.Clone(body.Topics), contracts.LegacyAgentSubject(body.SessionID))
		notice := d.consumers.registrationGap(body.SessionID)
		defer notice.refused(logger)
		move := d.consumers.registrationMove(body.SessionID)
		defer move.refused()
		answerFailure := func(err error) {
			if holdOutage(err) {
				answerOutage(rule, err)
				return
			}
			var entryErr *sessionEntryWriteError
			entryUnwritten := errors.As(err, &entryErr)
			if entryUnwritten && refusesCaller(entryErr.cause) {
				d.withdrawHeld(r, body.SessionID)
				refuseUnproven(entryErr.cause)
				return
			}
			if !rolesRenewed {
				d.registry.RecordRenewalFailures(body.SessionID, err, d.registry.CopiedRoles(body.SessionID), nil)
			}
			if entryUnwritten {
				logger.Error("listener session registry put failed", slog.String("session_id", body.SessionID), slog.String("error", entryErr.cause.Error()))
				refusals.writeStoreError(ctx, w, r, refusal.RegistryUnavailable, fmt.Errorf("session registry unavailable: %w", entryErr.cause), http.StatusServiceUnavailable)
				return
			}
			if (errors.Is(err, store.ErrInterestPlanConflict) || errors.Is(err, bus.ErrUnreadableSubject)) && d.registry.InterestUnreadable(ctx, body.SessionID) {
				renewing := hold
				if renewing == nil {
					renewing = &edgeTopicHold{sessionID: body.SessionID, tokenProjects: projects.Named, logger: logger, budgetEnds: budgetEnds, checkCounters: d.checkCounters, presence: d.presence}
				}
				renewing.renewThroughOutage(ctx, d.sessions, rule, present, nil)
			}
			logger.Warn("listener could not register the session's interest",
				slog.String("session_id", body.SessionID),
				slog.Any("topics", body.Topics),
				slog.String("error", err.Error()))
			cause := refusal.StoreUnavailable
			if errors.Is(err, store.ErrInterestPlanConflict) {
				cause = refusal.InterestPlanConflict
			}
			refusals.writeStoreError(ctx, w, r, cause, hold.roleRule().FailedAtRow(err), http.StatusServiceUnavailable)
		}
		answerRefusal := func(refusal *deliveryRefusal) {
			logger.Warn("listener refused a registration it can give no session consumer",
				slog.String("session_id", body.SessionID), slog.String("reason", refusal.Reason.String()), slog.Int("status", refusal.status))
			refusals.writeJSON(w, r, refusal.Reason, refusal.status, refusal.answer())
		}
		final := budgetEnds.Add(knownRecordWriteBound())
		registered, refusal, err := d.registerUnchanged(ctx, budgetEnds, machineID, body, requested, projects, brokerToken, principal, keyThumbprint, admission, hold, notice, asked)
		unchanged = registered.unchanged
		if refusal != nil {
			answerRefusal(refusal)
			return
		}
		if err != nil {
			answerFailure(err)
			return
		}
		if registered.unchanged {
			d.admitStored(r, body.SessionID)
			if d.afterRegistrationUnlock != nil {
				d.afterRegistrationUnlock(body.SessionID)
			}
			answer, _, renewal := registrationAnswer(ctx, body, requested, hold, released, registered, stated, statedNames)
			rolesRenewed = true
			if len(renewal.Unjudged) > 0 {
				answerOutage(rule, unjudgedRoles(renewal))
				return
			}
			if leaderHoldsAdmissionWithinBound(d, r, body.SessionID, admission, final) == nil {
				told := d.tellExpiry(r, final, body, registered.delivery, &answer, logger)
				d.presence.registered(r.Context(), present, budgetEnds)
				logRegistration(logger, body, true)
				logger.Info("listener registration accepted", slog.String("outcome", "accepted"), slog.Int("status", http.StatusOK))
				move.answeredOK()
				writeToldAnswer(w, r, answer, notice.answeredOK, told)
				accepted = true
				return
			}
			d.consumers.registrations.mark(body.SessionID)
			stated = stated.JudgedBy(renewal)
		}
		if !admission.ClearTried() {
			countFull()
		}
		generation := uint64(0)
		if d.consumers != nil {
			generation = d.consumers.registrations.begin(body.SessionID)
			defer d.consumers.registrations.finish(body.SessionID, generation, nil)
		}
		recordedKey, proofHash, issueProof, rekey := admission.RegistrationKey(keyThumbprint, presentedProof, caller.ActsForPersonOf(admission.KeyPrincipal()))
		registered, refusal, err = d.registerSession(ctx, budgetEnds, machineID, body, requested, projects, brokerToken, narrowed, hold, notice, move, logger, principal, recordedKey, asked, rule.checks()...)
		unchanged = registered.unchanged
		if refusal != nil {
			answerRefusal(refusal)
			return
		}
		if err != nil {
			answerFailure(err)
			return
		}
		d.admitStored(r, body.SessionID)
		if d.afterRegistrationUnlock != nil {
			d.afterRegistrationUnlock(body.SessionID)
		}
		answer, uncaptured, renewal := registrationAnswer(ctx, body, requested, hold, released, registered, stated, statedNames)
		rolesRenewed = true
		if len(renewal.Unjudged) > 0 {
			if registered.wroteRow {
				d.recordFailedRegistration(ctx, budgetEnds, body.SessionID, logger)
			}
			answerOutage(rule, unjudgedRoles(renewal))
			return
		}
		keyPrincipal := admission.KeyPrincipal()
		if recordedKey == keyThumbprint {
			keyPrincipal = principal
		}
		keyPrincipalThumbprint := recordedKey
		if recordedKey == "" || keyPrincipal == "" {
			keyPrincipal, keyPrincipalThumbprint = "", ""
		}
		var proof string
		if issueProof {
			var nonce [32]byte
			rand.Read(nonce[:])
			proof = base64.RawURLEncoding.EncodeToString(nonce[:])
			sum := sha256.Sum256([]byte(proof))
			proofHash = hex.EncodeToString(sum[:])
		}
		record := session.KnownSession{
			SessionID: body.SessionID, Title: body.Title, Capabilities: body.Capabilities,
			Topics: registered.row.Topics, Principal: principal, KeyThumbprint: recordedKey,
			KeyPrincipal: keyPrincipal, KeyPrincipalThumbprint: keyPrincipalThumbprint, ProofHash: proofHash,
			Scope: session.NewKnownScope(principal, projects).WithCredential(brokerToken),
		}
		if registered.wroteRow {
			admission = admission.WroteRow()
		}
		unconfirmed := leaderHoldsAdmissionWithinBound(d, r, record.SessionID, admission, final)
		record.Expiry = d.consumers.registeredExpiry(body, registered.delivery)
		stored, landed := answerRegistration(w, r, d, budgetEnds, admission, unconfirmed, record, present, answer, registered.delivery, proof, &body, notice, move, logger)
		accepted = stored
		if landed && rekey != "" {
			logger.Info("listener re-keyed a session's registration",
				slog.String("session_id", body.SessionID), slog.String("basis", rekey),
				slog.String("held_principal", admission.KeyPrincipal()), slog.String("principal", principal),
				slog.String("held_key_thumbprint", admission.HeldKey()), slog.String("key_thumbprint", recordedKey))
		}
		if stored && registered.entryRevision != 0 && registered.entry.SessionID == body.SessionID && registered.repairSettled {
			d.keepRegistration(body, projects, brokerToken, principal, machineID, generation, registered, uncaptured)
		}
	}
}

func statedEpochs(stated map[string]uint64) (store.HolderEpochs, map[string]string) {
	var epochs store.HolderEpochs
	var names map[string]string
	for name, epoch := range stated {
		if epoch == 0 {
			continue
		}
		if epochs == nil {
			epochs = make(store.HolderEpochs, len(stated))
			names = make(map[string]string, len(stated))
		}
		key := store.RoleClaimKeyOf(strings.TrimSpace(name))
		if held, twice := epochs[key]; twice && (held < epoch || (held == epoch && names[key] <= name)) {
			continue
		}
		epochs[key], names[key] = epoch, name
	}
	return epochs, names
}

func holderShown(r *http.Request, d *listenerDeps, sessionID string) store.HolderShown {
	if _, edge := heldProjects(r); !edge && d.privateProjects.holdOf(r) == nil {
		return nil
	}
	var answered map[string]bool
	return func(ctx context.Context, holder string) bool {
		if holder == sessionID {
			return true
		}
		if named, asked := answered[holder]; asked {
			return named
		}
		readCtx, cancel := clock.WithShownTimeout(d.clk(), ctx, sendRequestBound(roleHolderReadTimeout))
		defer cancel()
		named, err := holderNamed(readCtx, r, d, holder)
		if answered == nil {
			answered = make(map[string]bool, 1)
		}
		answered[holder] = err == nil && named
		return answered[holder]
	}
}

func unjudgedRoles(renewal store.RoleRenewal) error {
	return fmt.Errorf("weigh the holder epochs stated for roles %s: %w", store.DiagnosticNames(renewal.Unjudged), renewal.RuleErr)
}

func roleEffectRefusals(superseded []string, names map[string]string) []listenerwire.RoleEffectRefusal {
	if len(superseded) == 0 {
		return nil
	}
	refusals := make([]listenerwire.RoleEffectRefusal, 0, len(superseded))
	for _, role := range superseded {
		name, named := names[role]
		if !named {
			name = role
		}
		refusals = append(refusals, listenerwire.RoleEffectRefusal{Role: name, Reason: listenerwire.RoleEffectSuperseded})
	}
	return refusals
}

const knownRecordWriteTimeout = 1 * time.Second

func knownRecordWriteBound() time.Duration {
	return requestBoundAtLeast(knownRecordWriteTimeout)
}

func requestBoundAtLeast(bound time.Duration) time.Duration {
	return max(bound, sendRequestBound(bound))
}

func leaderHoldsAdmissionWithinBound(d *listenerDeps, r *http.Request, sessionID string, admission session.Admission, final time.Time) error {
	bounded, cancel := boundedUntil(d, r, knownRecordWriteBound(), final)
	defer cancel()
	return d.known.LeaderHoldsAdmission(bounded, sessionID, admission)
}

const (
	knownRecordRetryFirst = 100 * time.Millisecond
	knownRecordRetryMax   = 400 * time.Millisecond
	knownRecordLeaderRead = 250 * time.Millisecond
	knownRecordAttempts   = 5
)

func knownRecordUnsettled(err error) bool {
	return err != nil && !storeAnswer(err) && !errors.Is(err, session.ErrRecordWrittenSince) && !errors.Is(err, session.ErrKnownSessionsUnavailable)
}

func boundedUntil(d *listenerDeps, r *http.Request, bound time.Duration, final time.Time) (context.Context, context.CancelFunc) {
	ends := d.clk().Now().Add(bound)
	if final.Before(ends) {
		ends = final
	}
	bounded, cancel := d.clk().WithDeadline(r.Context(), ends)
	shown, _ := clock.WithShownDeadline(bounded)
	return shown, cancel
}

func answerRegistration(w http.ResponseWriter, r *http.Request, d *listenerDeps, budgetEnds time.Time, admission session.Admission, unconfirmed error, record session.KnownSession, present session.SessionEntry, answer listenerwire.SubscribeResponse, outcome sessionDeliveryOutcome, proof string, body *listenerwire.SubscribeRequest, notice *registrationGap, move *registrationMove, logger *logging.Logger) (stored, landed bool) {
	if d.consumers != nil && d.consumers.beforeAnswer != nil {
		d.consumers.beforeAnswer()
	}
	final := budgetEnds.Add(knownRecordWriteBound())
	ctx, cancel := boundedUntil(d, r, knownRecordWriteBound(), final)
	defer cancel()
	err := d.known.RecordRegistrationWithin(ctx, admission, record, sentSeries(d.checkCounters.FullRegistrationWrites, "bucket", "known_sessions"))
	landed = errors.Is(err, session.ErrRecordHoldsProof)
	answered, cancelRetry := ctx, context.CancelFunc(func() {})
	defer func() { cancelRetry() }()
	pause := knownRecordRetryFirst
	for attempt := 2; attempt <= knownRecordAttempts && knownRecordUnsettled(err); attempt++ {
		if final.Sub(d.clk().Now()) < pause+knownRecordRetryFirst+knownRecordLeaderRead {
			break
		}
		logger.Warn("listener known-session record write sent again: no answer settled the attempt before",
			slog.String("session_id", record.SessionID), slog.Int("attempt", attempt), slog.String("retry_in", pause.String()), slog.String("error", err.Error()))
		if clock.Real().Sleep(r.Context(), pause) != nil {
			break
		}
		cancelRetry()
		var readCtx context.Context
		readCtx, cancelRetry = d.clk().WithDeadline(r.Context(), final)
		writeCtx, cancelWrite := d.clk().WithDeadline(readCtx, final.Add(-knownRecordLeaderRead))
		err = d.known.RecordRegistrationAgainWithin(writeCtx, readCtx, admission, record, sentSeries(d.checkCounters.FullRegistrationWrites, "bucket", "known_sessions"))
		landed = landed || errors.Is(err, session.ErrRecordHoldsProof)
		cancelWrite()
		answered = readCtx
		pause = min(2*pause, knownRecordRetryMax)
	}
	standing := errors.Is(err, session.ErrRecordStands)
	settled := standing && storeAnswer(err) && !errors.Is(err, session.ErrRecordWrittenSince)
	stored = err == nil && d.known != nil
	landed = landed || stored
	owed := err == nil && d.expiryOwed(*body, outcome)
	var completionErr error
	if d.known != nil && !errors.Is(err, session.ErrKnownSessionsUnavailable) {
		reconcileCtx, cancelReconcile := d.clk().WithDeadline(r.Context(), final)
		completionErr = completeRegisteredTopics(reconcileCtx, d, record, admission, standing && !settled, unconfirmed == nil, sentSeries(d.checkCounters.FullRegistrationWrites, "bucket", "known_sessions"))
		cancelReconcile()
	}
	if completionErr != nil && (err == nil || standing) {
		fields := []slog.Attr{slog.String("session_id", record.SessionID), slog.String("error", completionErr.Error())}
		if errors.Is(completionErr, errAdmissionUnconfirmed) {
			fields = append(fields, slog.String("cause", unconfirmed.Error()))
		}
		logger.Warn("listener could not reconcile the known-session record's topics with the session's interest row; the registration is refused with the retryable 503", fields...)
		code, message := registrationCompletionCode(r.Context(), completionErr), completionErr.Error()
		if code != listenerwire.CodeMalformedRecord && !errors.Is(completionErr, bus.ErrRefused) {
			message = fmt.Sprintf("%s: %s", busUnansweredPrefix, message)
		}
		w.Header().Set("Retry-After", "1")
		d.registrationRefusals.writeJSON(w, r, refusal.AnswerStoreError, http.StatusServiceUnavailable,
			listenerwire.APIError{Code: code, Error: message})
		return false, landed
	}
	switch {
	case err == nil:
	case errors.Is(err, session.ErrKnownSessionsUnavailable) && !admission.Moving():
		answer.Warnings = append(answer.Warnings, knownBucketNotOpenWarning)
		warnKnownBucketNotOpen(logger, d.clk().Now(), record.SessionID)
	case standing && (settled || errors.Is(err, session.ErrRecordWrittenSince)):
		logger.Warn("listener known-session record not written; the record that stands names this registration's principal",
			slog.String("session_id", record.SessionID), slog.String("error", err.Error()))
	case errors.Is(err, session.ErrPrincipalUnrecorded) && (errors.Is(err, session.ErrRecordWrittenSince) || storeAnswer(err)):
		logger.Warn("listener known-session record not written; the record may name another principal",
			slog.String("session_id", record.SessionID), slog.String("error", err.Error()))
		w.Header().Set("Retry-After", "1")
		d.registrationRefusals.writeJSON(w, r, refusal.AnswerUnrecorded, http.StatusServiceUnavailable,
			listenerwire.APIError{Code: listenerwire.CodeAnswerUnrecorded, Error: err.Error()})
		return false, landed
	default:
		logger.Warn("listener known-session record not written; the registration is refused with the store's answer",
			slog.String("session_id", record.SessionID), slog.String("error", err.Error()))
		d.registrationRefusals.writeStoreError(answered, w, r, refusal.AnswerStoreError, err, http.StatusServiceUnavailable)
		return false, landed
	}
	if err == nil && d.known != nil && record.KeyThumbprint != "" {
		bucketCtx, cancelBucket := boundedUntil(d, r, knownRecordLeaderRead, final)
		bucket := d.known.RegistrationBucket(bucketCtx, admission)
		cancelBucket()
		if bucket != "" {
			answer.RegistrationProof = proof
			answer.RegistrationProofRevision = new(admission.Revision())
			answer.RegistrationProofBucket = bucket
		}
	}
	var told func()
	if owed {
		told = d.tellExpiry(r, final, *body, outcome, &answer, logger)
	}
	d.presence.registered(r.Context(), present, budgetEnds)
	move.answeredOK()
	if answer.RegistrationProof != "" {
		w.Header().Set("Cache-Control", "no-store")
	}
	logRegistration(logger, *body, false)
	logger.Info("listener registration accepted", slog.String("outcome", "accepted"), slog.Int("status", http.StatusOK))
	writeToldAnswer(w, r, answer, func(gap bool) {
		if d.consumers != nil {
			d.consumers.consumers.LossTold(record.SessionID)
		}
		notice.answeredOK(gap)
	}, told)
	d.records.testHooks().registrationAnswered()
	return stored, landed
}

func removeInterests(ctx context.Context, d *listenerDeps, sessionID string, topics []string, authority store.RoleReleaseAuthority) (removal store.InterestRemoval, unrecorded, err error) {
	defer d.lists.forget()
	if err := d.consumers.takeReturnBeforeRemoval(ctx, d, sessionID, topics); err != nil {
		return store.InterestRemoval{}, nil, err
	}
	mutation := &interestMutation{sent: sentSeries(d.checkCounters.RecordWrites, "term", "unsubscribe")}
	removal, err = d.registry.Remove(ctx, sessionID, topics, authority, mutation)
	unrecorded = reconcileRemoval(ctx, d, sessionID, removal, err, mutation)
	if err != nil {
		return store.InterestRemoval{}, unrecorded, err
	}
	if removal.Removed == nil {
		removal.Removed = []string{}
	}
	return removal, unrecorded, nil
}

// registerV1Routes registers each /v1 route behind checkRefusalCodes, which judges every 503 the
// route writes, however it writes it.
func registerV1Routes(mux *http.ServeMux, d *listenerDeps, machineID string, logger *logging.Logger) {
	v1 := privateRoutes{mux: refusalCheckedRoutes{mux}, deps: d}
	v1.Handle(subscribeRoute, d.records.registrationRoute(subscribeHandler(d, machineID, logger)))
	v1.HandleFunc("/v1/interests/unsubscribe", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var body listenerwire.UnsubscribeRequest
		if !decodeAPIBody(w, r, &body) {
			return
		}
		body.SessionID = strings.Clone(strings.TrimSpace(body.SessionID))
		body.ClientInstanceID = strings.TrimSpace(body.ClientInstanceID)
		if body.SessionID == "" {
			writeJSONError(w, http.StatusBadRequest, "session_id is required", "session_id")
			return
		}
		if refusal := sessionNotBound(r, logger, body.SessionID); refusal != "" {
			writeJSONError(w, http.StatusForbidden, refusal, "session_id")
			return
		}
		logger.Info("listener unsubscribe", slog.String("session_id", body.SessionID), slog.Any("topics", body.Topics))
		ctx, cancel := unsubscribeContext(r, d.clk(), body.Topics)
		defer cancel()
		hidden, _, err := sessionMutationHidden(ctx, r, d.privateProjects, d.sessions, d.known, body.SessionID)
		if err != nil {
			writeSessionMutationError(ctx, w, err)
			return
		}
		if hidden {
			writeJSON(w, http.StatusOK, listenerwire.UnsubscribeResponse{Removed: []string{}})
			return
		}
		rule := d.roleRuleOf(r)
		epochs, statedNames := statedEpochs(body.HolderEpochs)
		if err := epochs.JudgeableBy(rule); err != nil {
			writePrivateHoldError(w, err)
			return
		}
		release := store.RoleReleaseAuthority{
			ClientInstanceID: body.ClientInstanceID, Stated: store.NewHolderStatement(epochs, holderShown(r, d, body.SessionID)), Rule: rule,
			Elsewhere: d.roleReleaserFor(r, body.SessionID, body.ClientInstanceID, false),
		}
		removal, unrecorded, err := removeInterests(ctx, d, body.SessionID, body.Topics, release)
		warnTopicsUnrecorded(logger, body.SessionID, unrecorded)
		if errors.Is(err, errPrivateProjectsUnknown) {
			writePrivateHoldError(w, err)
			return
		}
		if errors.Is(err, errServedElsewhere) {
			moving := (sessionAsked{}).refusal(body.SessionID, err)
			writeJSON(w, moving.status, listenerwire.APIError{Error: moving.Error, Code: moving.Reason.String()})
			return
		}
		if err != nil {
			writeStoreError(ctx, w, err, listenerwire.FaultStatus)
			return
		}
		err = d.consumers.refollow(ctx, d, body.SessionID)
		if d.beforeUnsubscribeAnswer != nil {
			d.beforeUnsubscribeAnswer(body.SessionID)
		}
		if err != nil {
			writeStoreError(ctx, w, release.FailedAtRow(body.Topics, err), http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, http.StatusOK, listenerwire.UnsubscribeResponse{Removed: removal.Removed, RoleRefusals: roleEffectRefusals(removal.Superseded, statedNames)})
	})
	v1.HandleFunc("/v1/roles/set", roleSetHandler(d, machineID, logger))
	v1.HandleFunc("/v1/roles/set-if-holder", roleSetHandler(d, machineID, logger))
	v1.HandleFunc("/v1/roles/", roleGetHandler(d, logger))
	v1.HandleFunc("/v1/registry/", sessionEntryHandler(d))
	v1.HandleFunc("GET /v1/registry/{session}/controller-delivery", controllerDeliveryIntakeHandler(d, machineID, logger))
	v1.HandleFunc(sessionSuccessorsPattern, sessionSuccessorsHandler(d, logger))
	v1.HandleFunc("/v1/legion/agents", legionAgentsHandler(d, logger))
	v1.HandleFunc("/v1/legion/agents/sessions/", legionAgentSessionHandler(d, logger))
	v1.HandleFunc("/v1/legion/agents/roles/", legionAgentRoleHandler(d))
	v1.HandleFunc("/v1/legion/projects/", legionProjectHandler(d, logger))

	v1.Handle("/v1/interests/", adminInterestsHandler(routesTimeouts{d}, d.registry, d.sessions, d.repositories, func(ctx context.Context, sessionID string, rowChanged bool) error {
		recordFollowedTopics(ctx, d, sessionID, sentSeries(d.checkCounters.RecordWrites, "term", "interest_admin_delete"), rowChanged, logger)
		return d.consumers.refollow(ctx, d, sessionID)
	}, logger, d.checkCounters, d.privateProjects, d.known, d))
	v1.Handle("/v1/sessions", sessionsHandler(d))
	v1.Handle("/v1/sessions/", deleteSessionHandler(d, logger))
	v1.Handle(relaySocketPattern, relaySocketRoute(d.relaySockets))
	v1.HandleFunc(sendRoute, sendHandler(d, logger))
	v1.HandleFunc(searchSendRoute, sendHandler(d, logger))
	v1.HandleFunc(publishRoute, publishHandler(d, logger))
	v1.HandleFunc("GET "+listenerwire.CheckWaitPath, checkWaitHandler(d, logger, currentCheckWait(d.client)))
	v1.HandleFunc("/v1", func(w http.ResponseWriter, r *http.Request) {
		writeJSONError(w, http.StatusNotFound, "not found")
	})
	v1.HandleFunc("/v1/", func(w http.ResponseWriter, r *http.Request) {
		writeJSONError(w, http.StatusNotFound, "not found")
	})
}
