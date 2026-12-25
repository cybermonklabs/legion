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

const listenerServer = "the Envoy listener"

const refusalBodyLimit = 4096

var ErrNoHolder = errors.New("no live session holds the role")

var ErrHolderUnresponsive = errors.New("the role's holder is unresponsive")

const (
	ReasonHolderLapsed = roleholder.HolderLapsed
	StateLive          = "live"
	StateUnresponsive  = fault.EnvoyUnresponsive
)

const (
	ReasonReceiptTimeout = fault.EnvoyReceiptTimeout
	ReasonDeliveryFailed = fault.EnvoyDeliveryFailed
)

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

type Publisher interface {
	Publish(ctx context.Context, topic, message string, payload any, dedupeKey string) (holder string, err error)
	PublishKept(ctx context.Context, topic, message string, payload any, dedupeKey string) (kept bool, holder string, err error)
}

type HTTPPublisher struct {
	baseURL string
	token   string
	client  *http.Client
}

func New(baseURL, token string) *HTTPPublisher {
	return &HTTPPublisher{baseURL: strings.TrimRight(baseURL, "/"), token: token, client: &http.Client{Timeout: requestTimeout}}
}

func NewWithTransport(baseURL string, transport http.RoundTripper) *HTTPPublisher {
	return &HTTPPublisher{baseURL: strings.TrimRight(baseURL, "/"), client: &http.Client{
		Timeout: requestTimeout, Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (p *HTTPPublisher) Publish(ctx context.Context, topic, message string, payload any, dedupeKey string) (string, error) {
	answer, err := p.publish(ctx, topic, message, payload, dedupeKey, publishNotice)
	return answer.stored.Holder, err
}

// Stored is what PublishStored learns from the listener's 200: the holder, the event ID
// the holder's card names, and whether the stream already held the copy under the dedupe key
// (Duplicate). With Envoy-Reads: key-taken, the 200 of a repeat names the stored copy's event ID.
type Stored struct {
	Holder    string
	EventID   string
	Duplicate bool
}

// TaskPublisher is the publish of a task to the role its claim holds: Publish's request, answered
// with what the 200 says of the stored message (Stored) rather than its holder alone.
type TaskPublisher interface {
	PublishStored(ctx context.Context, topic, message string, payload any, dedupeKey string) (Stored, error)
}

// ErrUnreadAnswer means a PublishStored 200 does not identify the stored task. The listener
// may have stored it, so the caller keeps the outcome unknown.
var ErrUnreadAnswer = errors.New("unread task publish answer")

// PublishStored sends Envoy-Reads: key-taken so the caller can match the answer to the holder's
// card even after retrying the publish. An unreadable 200 or one without a holder or event ID
// returns a zero Stored and an error wrapping ErrUnreadAnswer.
func (p *HTTPPublisher) PublishStored(ctx context.Context, topic, message string, payload any, dedupeKey string) (Stored, error) {
	answer, err := p.publish(ctx, topic, message, payload, dedupeKey, publishStored)
	return answer.stored, err
}

func (p *HTTPPublisher) PublishKept(ctx context.Context, topic, message string, payload any, dedupeKey string) (bool, string, error) {
	answer, err := p.publish(ctx, topic, message, payload, dedupeKey, publishKept)
	return answer.kept, answer.stored.Holder, err
}

type published struct {
	kept   bool
	stored Stored
}

type publishMode uint8

const (
	publishNotice publishMode = iota
	publishStored
	publishKept
)

func (p *HTTPPublisher) publish(ctx context.Context, topic, message string, payload any, dedupeKey string, mode publishMode) (published, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return published{}, fmt.Errorf("encode notice payload for %s: %w", topic, err)
	}
	payloadText := string(encoded)
	keep := mode == publishKept
	body, err := json.Marshal(listenerwire.PublishRequest{
		MessageBody: listenerwire.MessageBody{Message: message, Payload: &payloadText, DedupeKey: dedupeKey, Handoff: new(false)},
		Topic:       topic,
		Keep:        &keep,
	})
	if err != nil {
		return published{}, fmt.Errorf("encode notice for %s: %w", topic, err)
	}
	route := p.baseURL + "/v1/messages/publish"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, route, bytes.NewReader(body))
	if err != nil {
		return published{}, fmt.Errorf("build notice publish request for %s: %w", topic, redact.RequestError(listenerServer, route, err))
	}
	request.Header.Set("Content-Type", "application/json")
	if mode == publishStored {
		request.Header.Set(listenerwire.ReadsHeader, listenerwire.ReadsKeyTaken)
	}
	if p.token != "" {
		request.Header.Set("Authorization", "Bearer "+p.token)
	}
	response, err := p.client.Do(request)
	if err != nil {
		return published{}, fmt.Errorf("publish notice to %s: %w", topic, redact.RequestError(listenerServer, route, err))
	}
	defer response.Body.Close()
	op := fault.EnvoyPublish
	if keep {
		op = fault.EnvoyPublishKept
	}
	answer, _ := fault.EnvoyStatus(op, response.StatusCode)
	switch answer {
	case fault.EnvoyWithBody:
		stored, err := storedFor(response.Body)
		if mode == publishStored {
			if err == nil {
				switch {
				case stored.Holder == "":
					err = errors.New("missing holder")
				case stored.EventID == "":
					err = errors.New("missing event_id")
				}
			}
			if err != nil {
				return published{}, fmt.Errorf("publish task to %s: %w: %w", topic, ErrUnreadAnswer, err)
			}
		}
		return published{stored: stored}, nil
	case fault.EnvoyKept:
		return published{kept: true}, nil
	}
	answered, cut, readErr := redact.ReadBounded(response.Body, refusalBodyLimit)
	if readErr != nil {
		return published{}, unreadAnswer("publish notice to "+topic, response.Status, readErr)
	}
	refusal := fmt.Errorf("publish notice to %s: listener returned %s: %s", topic, response.Status, excerpt(answered, cut))
	return published{}, publishRefusal(op, response.StatusCode, answered, refusal)
}

var errAnswerTooLong = errors.New("listener answer exceeds the body limit")

func storedFor(body io.Reader) (Stored, error) {
	read, cut, err := redact.ReadBounded(body, answerBodyLimit)
	if err != nil {
		return Stored{}, err
	}
	if cut {
		return Stored{}, errAnswerTooLong
	}
	var answer listenerwire.PublishResponse
	if err := json.Unmarshal(read, &answer); err != nil {
		return Stored{}, err
	}
	return Stored{Holder: answer.Holder, EventID: answer.EventID, Duplicate: answer.Duplicate}, nil
}

func publishRefusal(op fault.Op, status int, body []byte, refusal error) error {
	failure := fault.EnvoyPublishFailure(op, status, body, refusal)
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

func (p *HTTPPublisher) RoleHolder(ctx context.Context, role string) (holder, state string, err error) {
	answer, err := p.ReadRoleHolder(ctx, role)
	return answer.Holder, string(answer.HolderState), err
}

func (p *HTTPPublisher) ReadRoleHolder(ctx context.Context, role string) (listenerwire.RoleHolder, error) {
	target := fmt.Sprintf("%s/v1/roles/%s", p.baseURL, url.PathEscape(role))
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return listenerwire.RoleHolder{}, fmt.Errorf("build the role lookup for %s: %w", role, redact.RequestError(listenerServer, target, err))
	}
	if p.token != "" {
		request.Header.Set("Authorization", "Bearer "+p.token)
	}
	response, err := p.client.Do(request)
	if err != nil {
		return listenerwire.RoleHolder{}, fmt.Errorf("look up the holder of role %s: %w", role, redact.RequestError(listenerServer, target, err))
	}
	defer response.Body.Close()
	refused := func(reason string) error {
		return fmt.Errorf("look up the holder of role %s: %w", role, &RoleLookupRefused{Status: response.StatusCode, Reason: reason})
	}
	answerKind, failure := fault.EnvoyStatus(fault.EnvoyRoleLookup, response.StatusCode)
	if answerKind == fault.EnvoyWithBody {
		body, cut, readErr := redact.ReadBounded(response.Body, answerBodyLimit)
		if readErr != nil {
			return listenerwire.RoleHolder{}, unreadAnswer("look up the holder of role "+role, response.Status, readErr)
		}
		var answer listenerwire.RoleHolder
		if json.Unmarshal(body, &answer) != nil || answer.Holder == "" {
			return listenerwire.RoleHolder{}, refused("the listener's answer names no holder: " + excerpt(body, cut))
		}
		answer.HolderState = cmp.Or(answer.HolderState, listenerwire.SessionState(StateLive))
		return answer, nil
	}
	body, cut, readErr := redact.ReadBounded(response.Body, refusalBodyLimit)
	if answerKind == fault.EnvoyRoleRefusal {
		refusal, bodyFailure := fault.EnvoyRoleRefusalBody(fault.EnvoyRoleLookup, body, cut, readErr)
		if bodyFailure.Class == fault.Transient {
			if readErr != nil {
				return listenerwire.RoleHolder{}, unreadAnswer("look up the holder of role "+role, response.Status, &bodyFailure)
			}
			bodyFailure.Err = fmt.Errorf("the listener's 404 is unreadable: %s", excerpt(body, cut))
			return listenerwire.RoleHolder{}, fmt.Errorf("look up the holder of role %s: %w", role,
				&UnreadableRoleLookup{Status: response.StatusCode, Err: &bodyFailure})
		}
		switch {
		case refusal.Holder != "":
			return listenerwire.RoleHolder{Holder: refusal.Holder, HolderState: listenerwire.SessionState(cmp.Or(string(refusal.HolderState), "lapsed"))}, nil
		case refusal.Reason == roleholder.Unclaimed:
			return listenerwire.RoleHolder{}, nil
		}
		return listenerwire.RoleHolder{}, refused(fmt.Sprintf("the listener's 404 names no holder and gives reason %q, not %q: %s", refusal.Reason, roleholder.Unclaimed, excerpt(body, cut)))
	}
	if failure.Class == fault.Transient {
		return listenerwire.RoleHolder{}, fmt.Errorf("look up the holder of role %s: %w", role, &RoleLookupOutage{Status: response.StatusCode, Answer: response.Status + ": " + excerpt(body, cut)})
	}
	return listenerwire.RoleHolder{}, refused(fmt.Sprintf("listener returned %s: %s", response.Status, excerpt(body, cut)))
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
	InReplyTo      string
	IdempotencyKey string
	LiveOnly       bool
}

func (p *HTTPPublisher) Send(ctx context.Context, m Message) error {
	send := listenerwire.SendRequest{
		MessageBody: listenerwire.MessageBody{
			Source: "agent", SourceSession: m.SourceSession, Message: m.Text, IdempotencyKey: m.IdempotencyKey,
		},
		TargetSession: m.Target,
	}
	if m.InReplyTo != "" {
		send.InReplyTo = &m.InReplyTo
	}
	if m.LiveOnly {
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
		if failure.Class == fault.Permanent {
			return fmt.Errorf("%w: %w", err, ErrRefused)
		}
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, answerBodyLimit))
	return nil
}

var ErrRefused = errors.New("the listener refused the message")
