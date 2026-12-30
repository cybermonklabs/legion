package notify

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleholder"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

const requestTimeout = 10 * time.Second

const listenerServer = string(Listener)

const refusalBodyLimit = 4096

var ErrNoHolder = errors.New("no live session holds the role")

var ErrHolderUnresponsive = errors.New("the role's holder is unresponsive")

var ErrPublishRefused = errors.New("the listener refused the publish")

const (
	ReasonHolderLapsed = roleholder.HolderLapsed
	StateLive          = "live"
	StateUnresponsive  = fault.EnvoyUnresponsive
)

const (
	ReasonReceiptTimeout = fault.EnvoyReceiptTimeout
	ReasonDeliveryFailed = fault.EnvoyDeliveryFailed
)

// EndedError is the answer to a send whose first attempt the side kept, and which ended before a session read it.
// The send is over: it goes out again under no key.
type EndedError struct {
	Reason string
}

func (e *EndedError) Error() string {
	return "the message was kept for the role and ended unread (" + e.Reason + ")"
}

const (
	// FaultCaller is a role service that has no row for this daemon, or another one than the daemon states.
	// With the right row, the releases of the two do not fit.
	FaultCaller = "forbidden_caller"
	// FaultProject is a listener that refuses the role's project, which is this daemon's own, so the releases do not fit.
	// The daemon's row cannot cause it, and a row with a second project keeps the role service from starting.
	FaultProject = "topic_not_in_project"
	// FaultRequest is a role service or a listener that cannot read a message of this daemon, so the releases do not fit.
	FaultRequest = "unreadable_request"
)

// SetupFaults is each Fault of a SetupError.
var SetupFaults = []string{FaultCaller, FaultProject, FaultRequest}

// SetupError is a refusal that a wrong setup causes and that says nothing about the message. Fault is one word, the
// same for each message that waits for it, and Fix says what an operator has to put right.
type SetupError struct {
	Fault string
	Role  string
	Fix   string
}

func (e *SetupError) Error() string { return e.Fault + ": " + e.Fix }

const (
	AnswerNone       = "no_answer"
	AnswerUnreadable = "unreadable"
)

// UndecidedError is an outcome that says nothing about a send or about who holds a role: no answer, one that cannot
// be read, or the role service's `unavailable`. Answer is one word for what came: AnswerNone, AnswerUnreadable, the
// service's own word, or its error. After is the time that the answer asks its caller to wait, or 0 where it asks none.
type UndecidedError struct {
	Role   string
	Answer string
	After  time.Duration
	Err    error
}

func (e *UndecidedError) Error() string { return e.Err.Error() }

func (e *UndecidedError) Unwrap() error { return e.Err }

type ErrNotDelivered struct {
	Reason  string
	Holder  string
	EventID string
}

func (e ErrNotDelivered) Error() string {
	return fmt.Sprintf("the role's holder %q did not confirm event %s (%s)", e.Holder, e.EventID, e.Reason)
}

type ErrRefusedByHolder struct {
	Holder string
}

func (e ErrRefusedByHolder) Error() string {
	return fmt.Sprintf("the role's holder %q does not advertise the delivery mode", e.Holder)
}

type ErrPublishDenied = fault.EnvoyPublishDenied

type ErrMessageRefused = fault.EnvoyMessageRefused

const RoleTopicPrefix = core.RoleTopicPrefix

func StateTopic(token string) string {
	return "notifications.legion." + token + ".state"
}

func WorkerTopic(token string) string {
	return "notifications.legion." + token + ".worker"
}

// Published is a side's answer to a send it took. Kept says that no session has the send yet: the side delivers it to
// the role's next holder. Otherwise Holder is the session it reached, or empty where the side names none. Epoch orders
// the holders of the role, and is 0 where the side names none.
type Published struct {
	Holder string
	Epoch  uint64
	Kept   bool
}

// Holder is a side's answer to the question who holds a role. Session is empty where nobody does. Gone says that the
// side has given up the holder that it still names, which no answer of the listener says, since the listener frees such
// a role itself. Epoch orders the holders of the role, and is 0 where the side names none.
type Holder struct {
	Session string
	State   string
	Gone    bool
	Epoch   uint64
	Side    Side
}

// Side is the service that answers for roles.
type Side string

const (
	// Listener serves the roles of a stack that has not turned its daemon to the role service.
	Listener Side = "the Envoy listener"
	// RoleService serves the roles of a stack that has.
	RoleService Side = "the role service"
)

// Freed says, for a person who waits for role, when a silent holder no longer holds it.
func (s Side) Freed(role string) string {
	if s == RoleService {
		return "the role service names another session as the holder of " + role + ", or nobody, or has given that process up, which it does an hour after its last sign of life"
	}
	return "GET /v1/roles/" + role + " answers 404 with no holder (reason unclaimed) or names another session, at most " +
		"max(min(ENVOY_SESSION_MAX_AGE, ENVOY_SESSION_GONE_HORIZON), ENVOY_SESSION_LIVE_WINDOW) + ENVOY_ROLE_CLAIM_REAP_INTERVAL" +
		" after that process's last registration (ten minutes with the defaults, about 65 minutes where the session bucket keeps records past the gone horizon), longer across a listener restart or a reaper read that fails"
}

// Roles sends messages to roles and asks who holds one. Where WaitsForAnswer is true, a send without an answer can
// still reach its role, so a sender's own time limit ends a message only with an answer that refuses it.
type Roles interface {
	Publish(ctx context.Context, topic, message string, payload any, dedupeKey string) (Published, error)
	PublishKept(ctx context.Context, topic, message string, payload any, dedupeKey string) (Published, error)
	RoleHolder(ctx context.Context, role string) (Holder, error)
	WaitsForAnswer() bool
}

type HTTPPublisher struct {
	baseURL       string
	token         string
	sourceSession string
	client        *http.Client
}

func New(baseURL, token string) *HTTPPublisher {
	return &HTTPPublisher{baseURL: strings.TrimRight(baseURL, "/"), token: token, client: &http.Client{Timeout: requestTimeout}}
}

func NewWithTransport(baseURL string, transport http.RoundTripper, sourceSession string) *HTTPPublisher {
	return &HTTPPublisher{baseURL: strings.TrimRight(baseURL, "/"), sourceSession: sourceSession, client: &http.Client{
		Timeout: requestTimeout, Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (p *HTTPPublisher) Publish(ctx context.Context, topic, message string, payload any, dedupeKey string) (Published, error) {
	return p.publish(ctx, topic, message, payload, dedupeKey, false)
}

func (p *HTTPPublisher) PublishKept(ctx context.Context, topic, message string, payload any, dedupeKey string) (Published, error) {
	return p.publish(ctx, topic, message, payload, dedupeKey, true)
}

func (p *HTTPPublisher) publish(ctx context.Context, topic, message string, payload any, dedupeKey string, keep bool) (Published, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return Published{}, fmt.Errorf("encode notice payload for %s: %w", topic, err)
	}
	payloadText := string(encoded)
	var sourceSession string
	if strings.HasPrefix(topic, RoleTopicPrefix) {
		sourceSession = p.sourceSession
	}
	body, err := json.Marshal(listenerwire.PublishRequest{
		MessageBody: listenerwire.MessageBody{SourceSession: sourceSession, Message: message, Payload: &payloadText, DedupeKey: dedupeKey, Handoff: new(false)},
		Topic:       topic,
		Keep:        &keep,
	})
	if err != nil {
		return Published{}, fmt.Errorf("encode notice for %s: %w", topic, err)
	}
	route := p.baseURL + "/v1/messages/publish"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, route, bytes.NewReader(body))
	if err != nil {
		return Published{}, fmt.Errorf("build notice publish request for %s: %w", topic, redact.RequestError(listenerServer, route, err))
	}
	request.Header.Set("Content-Type", "application/json")
	if p.token != "" {
		request.Header.Set("Authorization", "Bearer "+p.token)
	}
	response, err := p.client.Do(request)
	if err != nil {
		return Published{}, fmt.Errorf("publish notice to %s: %w", topic, redact.RequestError(listenerServer, route, err))
	}
	defer response.Body.Close()
	op := fault.EnvoyPublish
	if keep {
		op = fault.EnvoyPublishKept
	}
	answer, _ := fault.EnvoyStatus(op, response.StatusCode)
	switch answer {
	case fault.EnvoyWithBody:
		return Published{Holder: storedFor(response.Body)}, nil
	case fault.EnvoyKept:
		return Published{Kept: true}, nil
	}
	answered, cut, readErr := redact.ReadBounded(response.Body, refusalBodyLimit)
	if readErr == nil && cut {
		_, readErr = io.Copy(io.Discard, response.Body)
	}
	if readErr != nil {
		return Published{}, unreadAnswer("publish notice to "+topic, response.Status, readErr)
	}
	refusal := fmt.Errorf("publish notice to %s: listener returned %s: %s", topic, response.Status, excerpt(answered, cut))
	return Published{}, publishRefusal(op, response.StatusCode, answered, refusal)
}

func storedFor(body io.Reader) string {
	read, cut, err := redact.ReadBounded(body, answerBodyLimit)
	if err != nil || cut {
		return ""
	}
	var answer listenerwire.PublishResponse
	if json.Unmarshal(read, &answer) != nil {
		return ""
	}
	return answer.Holder
}

func publishRefusal(op fault.Op, status int, body []byte, refusal error) error {
	failure := fault.EnvoyPublishFailure(op, status, body, refusal)
	err := typedPublishError(failure, status, refusal)
	if failure.Refused {
		return refusedPublish{err}
	}
	return err
}

func typedPublishError(failure fault.EnvoyDelivery, status int, refusal error) error {
	switch failure.Class {
	case fault.Gone:
		return fmt.Errorf("%w: %w", refusal, ErrNoHolder)
	case fault.CallerFault:
		return fmt.Errorf("%w: %w", refusal, ErrRefusedByHolder{Holder: failure.Holder})
	case fault.Permanent:
		if failure.Code == fault.EnvoyPublishDeniedCode {
			return fmt.Errorf("%w: %w", refusal, ErrPublishDenied{Message: failure.Message})
		}
		return fmt.Errorf("%w: %w", refusal, ErrMessageRefused{Status: status, Message: failure.Message})
	case fault.Transient:
		switch failure.Code {
		case fault.EnvoyHolderUnresponsive:
			return fmt.Errorf("%w: %w", refusal, ErrHolderUnresponsive)
		case fault.EnvoyReceiptTimeout, fault.EnvoyDeliveryFailed:
			return fmt.Errorf("%w: %w", refusal, ErrNotDelivered{Reason: failure.Code, Holder: failure.Holder, EventID: failure.EventID})
		}
	}
	return refusal
}

type refusedPublish struct{ error }

func (r refusedPublish) Unwrap() error { return r.error }

func (refusedPublish) Is(target error) bool { return target == ErrPublishRefused }

type SessionDeleted struct {
	Deleted bool
	Reason  string
}

type SessionRegistration struct {
	Registered       bool
	ClientInstanceID string
	LastSeen         int64
}

const answerBodyLimit = 1 << 20

func (p *HTTPPublisher) ReadSessionRegistration(ctx context.Context, session string) (SessionRegistration, error) {
	target := fmt.Sprintf("%s/v1/registry/%s?include=unresponsive&view=registration", p.baseURL, url.PathEscape(session))
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return SessionRegistration{}, fmt.Errorf("build the registration read for %s: %w", session, redact.RequestError(listenerServer, target, err))
	}
	if p.token != "" {
		request.Header.Set("Authorization", "Bearer "+p.token)
	}
	response, err := p.client.Do(request)
	if err != nil {
		return SessionRegistration{}, fmt.Errorf("read the registration of session %s: %w", session, redact.RequestError(listenerServer, target, err))
	}
	defer response.Body.Close()
	answer, failure := fault.EnvoyStatus(fault.EnvoyRegistrationGet, response.StatusCode)
	if answer == fault.EnvoyWithBody {
		body, err := io.ReadAll(io.LimitReader(response.Body, answerBodyLimit))
		if err != nil {
			return SessionRegistration{}, fmt.Errorf("read the registration of session %s: %w", session, err)
		}
		var entry listenerwire.SessionRegistration
		if err := json.Unmarshal(body, &entry); err != nil {
			return SessionRegistration{}, fmt.Errorf("read the registration of session %s: %w", session, err)
		}
		return SessionRegistration{Registered: true, ClientInstanceID: entry.ClientInstanceID, LastSeen: entry.LastSeen}, nil
	}
	if failure.Class == fault.Gone {
		return SessionRegistration{}, nil
	}
	body, cut, _ := redact.ReadBounded(response.Body, refusalBodyLimit)
	return SessionRegistration{}, fmt.Errorf("read the registration of session %s: listener returned %s: %s",
		session, response.Status, excerpt(body, cut))
}

// WaitsForAnswer is false: a sender of the listener's stacks ends a message at its time limit before the next send.
func (p *HTTPPublisher) WaitsForAnswer() bool { return false }

func (p *HTTPPublisher) RoleHolder(ctx context.Context, role string) (Holder, error) {
	target := fmt.Sprintf("%s/v1/roles/%s", p.baseURL, url.PathEscape(role))
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return Holder{}, fmt.Errorf("build the role lookup for %s: %w", role, redact.RequestError(listenerServer, target, err))
	}
	if p.token != "" {
		request.Header.Set("Authorization", "Bearer "+p.token)
	}
	response, err := p.client.Do(request)
	if err != nil {
		return Holder{}, fmt.Errorf("look up the holder of role %s: %w", role, redact.RequestError(listenerServer, target, err))
	}
	defer response.Body.Close()
	refused := func(reason string) error {
		return fmt.Errorf("look up the holder of role %s: %w", role, &RoleLookupRefused{Status: response.StatusCode, Reason: reason})
	}
	answerKind, failure := fault.EnvoyStatus(fault.EnvoyRoleLookup, response.StatusCode)
	if answerKind == fault.EnvoyWithBody {
		body, cut, readErr := redact.ReadBounded(response.Body, answerBodyLimit)
		if readErr != nil {
			return Holder{}, unreadAnswer("look up the holder of role "+role, response.Status, readErr)
		}
		var answer listenerwire.RoleHolder
		if json.Unmarshal(body, &answer) != nil || answer.Holder == "" {
			return Holder{}, refused("the listener's answer names no holder: " + excerpt(body, cut))
		}
		return Holder{Session: answer.Holder, State: cmp.Or(string(answer.HolderState), StateLive), Side: Listener}, nil
	}
	body, cut, readErr := redact.ReadBounded(response.Body, refusalBodyLimit)
	if answerKind == fault.EnvoyRoleRefusal {
		refusal, bodyFailure := fault.EnvoyRoleRefusalBody(fault.EnvoyRoleLookup, body, cut, readErr)
		if bodyFailure.Class == fault.Transient {
			if readErr != nil {
				return Holder{}, unreadAnswer("look up the holder of role "+role, response.Status, &bodyFailure)
			}
			bodyFailure.Err = fmt.Errorf("the listener's 404 is unreadable: %s", excerpt(body, cut))
			return Holder{}, fmt.Errorf("look up the holder of role %s: %w", role,
				&UnreadableRoleLookup{Status: response.StatusCode, Err: &bodyFailure})
		}
		switch {
		case refusal.Holder != "":
			return Holder{Session: refusal.Holder, State: cmp.Or(string(refusal.HolderState), "lapsed"), Side: Listener}, nil
		case refusal.Reason == roleholder.Unclaimed:
			return Holder{}, nil
		}
		return Holder{}, refused(fmt.Sprintf("the listener's 404 names no holder and gives reason %q, not %q: %s", refusal.Reason, roleholder.Unclaimed, excerpt(body, cut)))
	}
	if failure.Class == fault.Transient {
		return Holder{}, fmt.Errorf("look up the holder of role %s: %w", role, &RoleLookupOutage{Status: response.StatusCode, Answer: response.Status + ": " + excerpt(body, cut)})
	}
	return Holder{}, refused(fmt.Sprintf("listener returned %s: %s", response.Status, excerpt(body, cut)))
}

type RoleLookupRefused struct {
	Status int
	Reason string
}

func (e *RoleLookupRefused) Error() string {
	return fmt.Sprintf("the Envoy listener refuses the role lookup (status %d): %s", e.Status, e.Reason)
}

type UnreadableRoleLookup struct {
	Status int
	Err    *fault.Error
}

func (e *UnreadableRoleLookup) Error() string { return e.Err.Error() }
func (e *UnreadableRoleLookup) Unwrap() error { return e.Err }

type RoleLookupOutage struct {
	Status int
	Answer string
}

func (e *RoleLookupOutage) Error() string { return "listener returned " + e.Answer }

func excerpt(body []byte, cut bool) string {
	text := redact.Read(string(body), cut)
	if len(text) > refusalBodyLimit {
		text, _ = redact.Bytes(text, refusalBodyLimit)
	}
	return strings.TrimSpace(text)
}

func unreadAnswer(what, status string, err error) error {
	return fmt.Errorf("%s: the listener answered %s, and its answer could not be read to its end: %w", what, status, err)
}

type DeleteConditions struct {
	ClientInstanceID   string
	NotRegisteredAfter time.Time
}

func (p *HTTPPublisher) DeleteSession(ctx context.Context, session string, conditions DeleteConditions) (SessionDeleted, error) {
	target := fmt.Sprintf("%s/v1/sessions/%s?if_not_registered_after=%d",
		p.baseURL, url.PathEscape(session), conditions.NotRegisteredAfter.UnixMilli())
	if conditions.ClientInstanceID != "" {
		target += "&client_instance_id=" + url.QueryEscape(conditions.ClientInstanceID)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodDelete, target, nil)
	if err != nil {
		return SessionDeleted{}, fmt.Errorf("build the session delete for %s: %w", session, redact.RequestError(listenerServer, target, err))
	}
	if p.token != "" {
		request.Header.Set("Authorization", "Bearer "+p.token)
	}
	response, err := p.client.Do(request)
	if err != nil {
		return SessionDeleted{}, fmt.Errorf("delete session %s: %w", session, redact.RequestError(listenerServer, target, err))
	}
	defer response.Body.Close()
	answer, failure := fault.EnvoyStatus(fault.EnvoyRegistrationDelete, response.StatusCode)
	if answer == fault.EnvoyWithBody {
		body, readErr := io.ReadAll(io.LimitReader(response.Body, refusalBodyLimit))
		if readErr != nil {
			return SessionDeleted{}, unreadAnswer("delete session "+session, response.Status, readErr)
		}
		var kept listenerwire.DeleteSessionResponse
		if json.Unmarshal(body, &kept) == nil && kept.Deleted != nil {
			return SessionDeleted{Deleted: *kept.Deleted, Reason: kept.Reason}, nil
		}
		return SessionDeleted{Deleted: true}, nil
	}
	if answer == fault.EnvoyNoContent || failure.Class == fault.Gone {
		return SessionDeleted{Deleted: true}, nil
	}
	body, cut, _ := redact.ReadBounded(response.Body, refusalBodyLimit)
	return SessionDeleted{}, fmt.Errorf("delete session %s: listener returned %s: %s", session, response.Status, excerpt(body, cut))
}

type Message struct {
	Target         string
	SourceSession  string
	Text           string
	Payload        string
	InReplyTo      string
	IdempotencyKey string
	LiveOnly       bool
	ConnectedOnly  bool
}

func (p *HTTPPublisher) Send(ctx context.Context, m Message) error {
	if m.SourceSession == "" {
		m.SourceSession = p.sourceSession
	}
	send := listenerwire.SendRequest{
		MessageBody: listenerwire.MessageBody{
			Source: "agent", SourceSession: m.SourceSession, Message: m.Text, IdempotencyKey: m.IdempotencyKey,
		},
		TargetSession: m.Target, ConnectedOnly: m.ConnectedOnly,
	}
	if m.Payload != "" {
		send.Payload = &m.Payload
	}
	if m.InReplyTo != "" {
		send.InReplyTo = &m.InReplyTo
	}
	if m.LiveOnly || m.ConnectedOnly {
		send.Handoff = new(false)
	}
	body, err := json.Marshal(send)
	if err != nil {
		return fmt.Errorf("encode the message to %s: %w", m.Target, err)
	}
	route := p.baseURL + "/v1/messages/send"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, route, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build the message to %s: %w", m.Target, redact.RequestError(listenerServer, route, err))
	}
	request.Header.Set("Content-Type", "application/json")
	if p.token != "" {
		request.Header.Set("Authorization", "Bearer "+p.token)
	}
	response, err := p.client.Do(request)
	if err != nil {
		return fmt.Errorf("send the message to %s: %w", m.Target, redact.RequestError(listenerServer, route, err))
	}
	defer response.Body.Close()
	answer, failure := fault.EnvoyStatus(fault.EnvoyMessageSend, response.StatusCode)
	if answer != fault.EnvoyWithBody {
		refusal, cut, _ := redact.ReadBounded(response.Body, refusalBodyLimit)
		err := fmt.Errorf("send the message to %s: listener returned %s: %s", m.Target, response.Status, excerpt(refusal, cut))
		if m.ConnectedOnly && (response.StatusCode == http.StatusNotFound || response.StatusCode == http.StatusConflict) {
			return fmt.Errorf("%w: %w", err, ErrNoHolder)
		}
		if failure.Class == fault.Permanent {
			if refused, ok := messageRefusal(response.StatusCode, refusal, err); ok {
				return fmt.Errorf("%w: %w: %w", err, ErrRefused, refused)
			}
			return fmt.Errorf("%w: %w", err, ErrRefused)
		}
		return err
	}
	if m.ConnectedOnly {
		var sent listenerwire.SendResponse
		if err := json.NewDecoder(io.LimitReader(response.Body, answerBodyLimit)).Decode(&sent); err != nil {
			return unreadAnswer("send the message to "+m.Target, response.Status, err)
		}
		if sent.Recipient != m.Target || sent.State != "connected" || sent.RecipientState != StateLive {
			return fmt.Errorf("send to %s returned recipient %q in state %q (%s): %w", m.Target, sent.Recipient, sent.State, sent.RecipientState, ErrNoHolder)
		}
		return nil
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, answerBodyLimit))
	return nil
}

// SessionWake asks the listener to read or decide a fenced outbox delivery.
func (p *HTTPPublisher) SessionWake(ctx context.Context, wake listenerwire.SessionWakeRequest) (listenerwire.SessionWakeResponse, error) {
	var result listenerwire.SessionWakeResponse
	wake = wake.ForHTTP()
	body, err := json.Marshal(wake)
	if err != nil {
		return result, err
	}
	route := p.baseURL + listenerwire.SessionWakeRoute
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, route, bytes.NewReader(body))
	if err != nil {
		return result, redact.RequestError(listenerServer, route, err)
	}
	request.Header.Set("Content-Type", "application/json")
	if p.token != "" {
		request.Header.Set("Authorization", "Bearer "+p.token)
	}
	response, err := p.client.Do(request)
	if err != nil {
		return result, redact.RequestError(listenerServer, route, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, cut, _ := redact.ReadBounded(response.Body, refusalBodyLimit)
		failure := fmt.Errorf("session wake %s: listener returned %s: %s", wake.Action, response.Status, excerpt(body, cut))
		var refusal listenerwire.APIError
		switch {
		case wake.Action == listenerwire.WakeOriginal && response.StatusCode == http.StatusConflict:
			return result, fmt.Errorf("%w: %w", failure, ErrNoHolder)
		case wake.Action == listenerwire.WakeOriginal && response.StatusCode == http.StatusUnprocessableEntity &&
			json.Unmarshal(body, &refusal) == nil && refusal.Code == listenerwire.CodeWakeRefused:
			return result, fmt.Errorf("%w: %w", failure, ErrRefused)
		case wake.Action == listenerwire.WakeOriginal && response.StatusCode == http.StatusRequestEntityTooLarge:
			return result, fmt.Errorf("%w: %w", failure, ErrRefused)
		default:
			return result, failure
		}
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, answerBodyLimit)).Decode(&result); err != nil {
		return result, unreadAnswer("read session wake outcome", response.Status, err)
	}
	if result.DeliveryDigest != wake.DeliveryDigest || result.Guard.Stream == "" || result.Guard.Sequence == 0 ||
		(wake.Action != listenerwire.WakePrepare && result.Guard != wake.Guard) ||
		(result.State != listenerwire.WakeOpen && result.State != listenerwire.WakeOriginal && result.State != listenerwire.WakeFallback) ||
		(result.EventID != "") != (result.State == listenerwire.WakeOriginal) {
		return listenerwire.SessionWakeResponse{}, fmt.Errorf("the listener's outcome does not match the original session wake")
	}
	return result, nil
}

var ErrRefused = errors.New("the listener refused the message")

// messageRefusal reads a send's 400 or 413 answer the way a publish reads it
// (fault.EnvoyPublishFailure): with the listener's reason in its body, the listener refused the
// message itself, and the same message is refused however often it is sent. Any other answer, and a
// 400 or 413 with no reason, is no such refusal.
func messageRefusal(status int, body []byte, cause error) (ErrMessageRefused, bool) {
	if status != http.StatusBadRequest && status != http.StatusRequestEntityTooLarge {
		return ErrMessageRefused{}, false
	}
	failure := fault.EnvoyPublishFailure(fault.EnvoyPublish, status, body, cause)
	if failure.Class != fault.Permanent || failure.Code != fault.EnvoyMessageRefusedCode {
		return ErrMessageRefused{}, false
	}
	return ErrMessageRefused{Status: status, Message: failure.Message}, true
}
