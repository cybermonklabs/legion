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

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleholder"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/httpwait"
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

// ErrStreamRefused is a publish a listener that tells the stream's refusal apart answered 409
// because the message bus stream refused the message itself, its publish to the topic or its
// forward to the role's holder: a message or headers past the stream's maxima, a message too large
// for the store, or a sealed stream. Its body carries the code listenerwire.CodeStreamRefused,
// which is what this reads it by, and the answer carries no Retry-After. Message is the body's
// error, which names the stream's own reason; it is bounded by refusalBodyLimit as the refusal is.
// The stream refuses the same message however often it is sent, so sending it again changes
// nothing until an operator changes the stream (replaces a sealed one, or raises the maximum it
// refused the message under) or the message itself changes. Any other 409 (one with no such code,
// or whose body is not JSON) stays a plain refusal, which FinalRefusal reads by its status. A
// listener that tells this refusal apart writes the code; a listener before that answered the same
// refusal 503 with Retry-After or 504, which this daemon reads as a failure the same message sent
// again can cure.
type ErrStreamRefused struct {
	Message string
}

func (e ErrStreamRefused) Error() string {
	return fmt.Sprintf("the message bus stream refused the message (%s)", e.Message)
}

// ErrPublishRefused is an answer of the listener's publish route that is not its acceptance, as
// every refusal Publish and PublishKept return carries it beside whichever of the errors above its body
// names: Status is the answer's HTTP status and Code the code its JSON body names, its `code`
// (listenerwire.APIError) or else its `reason` (listenerwire.RoleRefusal,
// listenerwire.SenderRateLimited, listenerwire.CapabilityRefusal, listenerwire.RoleSendFailure),
// "" for a body that names neither or is not JSON. A publish the listener never answered, and an
// answer whose body could not be read to its end, carry none. FinalRefusal reads it.
type ErrPublishRefused struct {
	Status int
	Code   string
	// TokenInvalidated reports that the broker token presentation was
	// invalidated or already superseded; the next request uses the current token and trades only when it must.
	TokenInvalidated bool
}

func (e ErrPublishRefused) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("refused with status %d and no code", e.Status)
	}
	return fmt.Sprintf("refused with status %d and code %s", e.Status, e.Code)
}

// ErrRetryAfter carries the listener's Retry-After floor for an HTTP 429 answer (its raw HTTP
// Retry-After header and any sender_rate_limited body retry_after_seconds), preserved even when
// the response body could not be read.
type ErrRetryAfter struct {
	Header      string
	BodySeconds int
}

func (e ErrRetryAfter) Error() string {
	if e.Header != "" {
		return "retry after " + e.Header
	}
	return fmt.Sprintf("retry after %ds", e.BodySeconds)
}

// RetryAfter returns the wait named by a listener 429 refusal at now, parsing HTTP Retry-After
// through internal/httpwait and keeping compatibility with body-only sender_rate_limited waits.
func RetryAfter(err error, now time.Time) time.Duration {
	var ra ErrRetryAfter
	if !errors.As(err, &ra) {
		return 0
	}
	wait := httpwait.ParseRetryAfter(ra.Header, now)
	if ra.BodySeconds > 0 {
		if bodyWait := httpwait.Seconds(uint64(ra.BodySeconds)); bodyWait > wait {
			wait = bodyWait
		}
	}
	return wait
}

// ReasonSenderRateLimited is the reason of the listener's 429 to a publish whose sending session
// has spent its count (listenerwire.SenderRateLimited): it names the seconds after which the same
// message is taken, so it is no final refusal.
const ReasonSenderRateLimited = "sender_rate_limited"

// FinalRefusal is the one rule of the daemon for which answers of the listener end a role message
// for good, and returns the refusal it read, whose status and code the ERROR line that ends the
// row names. It is final where err carries the listener's answer (ErrPublishRefused) with a status
// the Envoy policy reads as final (fault.EnvoyPublishFinal: a 4xx that is no outage, so neither a
// 408 nor any 429), a 409 stream_refused (ErrStreamRefused) among them, except:
//   - the 404 that says no live session holds the role and nothing was kept (ErrNoHolder,
//     ErrHolderUnresponsive);
//   - a complete 401 BROKER_TOKEN_NOT_ACTIVE whose exact presented broker token
//     cipherclient.NewTokenTransport then had the client drop (TokenInvalidated): dropped, or
//     already superseded, since Client.Drop keeps a newer token the client holds. Either way the
//     refused token is not presented again by a request that reads the client's token after this
//     refusal.
//
// Fixed-token, plain-transport, and absent-credential 401s, generic 401s, 403s, and all other
// 4xx refusals remain final. A transport error or an answer whose body could not be read carries
// no ErrPublishRefused and is not final.
func FinalRefusal(err error) (ErrPublishRefused, bool) {
	var refused ErrPublishRefused
	if !errors.As(err, &refused) || errors.Is(err, ErrNoHolder) || errors.Is(err, ErrHolderUnresponsive) {
		return ErrPublishRefused{}, false
	}
	if !fault.EnvoyPublishFinal(refused.Status) {
		return ErrPublishRefused{}, false
	}
	if refused.TokenInvalidated {
		return ErrPublishRefused{}, false
	}
	return refused, true
}

// answerCode is the code a refusal's body names (ErrPublishRefused.Code): its `code`, else its `reason`,
// and "" for a body that names neither or is not a JSON object. The body is read through the wire
// package's own types, as every answer of the listener is: the code through listenerwire.APIError,
// and the reason through listenerwire.CapabilityRefusal, whose other members are strings, so it
// reads the `reason` member that each refusal naming a reason carries under the same name.
func answerCode(body []byte) string {
	var coded listenerwire.APIError
	var reasoned listenerwire.CapabilityRefusal
	if json.Unmarshal(body, &coded) != nil || json.Unmarshal(body, &reasoned) != nil {
		return ""
	}
	return cmp.Or(coded.Code, reasoned.Reason)
}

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
	answer, err := p.publish(ctx, topic, message, payload, dedupeKey, false)
	return answer.holder, err
}

func (p *HTTPPublisher) PublishKept(ctx context.Context, topic, message string, payload any, dedupeKey string) (bool, string, error) {
	answer, err := p.publish(ctx, topic, message, payload, dedupeKey, true)
	return answer.kept, answer.holder, err
}

type published struct {
	kept   bool
	holder string
}

func (p *HTTPPublisher) publish(ctx context.Context, topic, message string, payload any, dedupeKey string, keep bool) (published, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return published{}, fmt.Errorf("encode notice payload for %s: %w", topic, err)
	}
	payloadText := string(encoded)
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
		return published{holder: storedFor(response.Body)}, nil
	case fault.EnvoyKept:
		return published{kept: true}, nil
	}
	rawRetryAfter := strings.TrimSpace(response.Header.Get("Retry-After"))
	answered, cut, readErr := redact.ReadBounded(response.Body, refusalBodyLimit)
	if readErr != nil {
		// is unknown, so it is the failure a request that never got its answer is. Preserve any
		// 429 Retry-After header floor even when the body could not be read.
		unread := unreadAnswer("publish notice to "+topic, response.Status, readErr)
		if answer == fault.EnvoyRetryAfter && rawRetryAfter != "" {
			return published{}, fmt.Errorf("%w (%w)", unread, ErrRetryAfter{Header: rawRetryAfter})
		}
		return published{}, unread
	}
	code := answerCode(answered)
	refusal := fmt.Errorf("publish notice to %s: listener returned %s: %s (%w)", topic, response.Status, excerpt(answered, cut),
		ErrPublishRefused{Status: response.StatusCode, Code: code, TokenInvalidated: cipherclient.TokenInvalidated(response)})
	if answer == fault.EnvoyRetryAfter {
		var bodySeconds int
		if code == ReasonSenderRateLimited {
			var limited listenerwire.SenderRateLimited
			if json.Unmarshal(answered, &limited) == nil && limited.RetryAfterSeconds > 0 {
				bodySeconds = limited.RetryAfterSeconds
			}
		}
		if rawRetryAfter != "" || bodySeconds > 0 {
			refusal = fmt.Errorf("%w (%w)", refusal, ErrRetryAfter{Header: rawRetryAfter, BodySeconds: bodySeconds})
		}
	}
	return published{}, publishRefusal(op, response.StatusCode, answered, refusal)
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
	switch failure.Class {
	case fault.Gone:
		return fmt.Errorf("%w: %w", refusal, ErrNoHolder)
	case fault.CallerFault:
		return fmt.Errorf("%w: %w", refusal, ErrRefusedByHolder{Holder: failure.Holder})
	case fault.Permanent:
		switch failure.Code {
		case fault.EnvoyPublishDeniedCode:
			return fmt.Errorf("%w: %w", refusal, ErrPublishDenied{Message: failure.Message})
		case fault.EnvoyStreamRefusedCode:
			return fmt.Errorf("%w: %w", refusal, ErrStreamRefused{Message: failure.Message})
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
	target := fmt.Sprintf("%s/v1/roles/%s", p.baseURL, url.PathEscape(role))
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return "", "", fmt.Errorf("build the role lookup for %s: %w", role, redact.RequestError(listenerServer, target, err))
	}
	if p.token != "" {
		request.Header.Set("Authorization", "Bearer "+p.token)
	}
	response, err := p.client.Do(request)
	if err != nil {
		return "", "", fmt.Errorf("look up the holder of role %s: %w", role, redact.RequestError(listenerServer, target, err))
	}
	defer response.Body.Close()
	refused := func(reason string) error {
		return fmt.Errorf("look up the holder of role %s: %w", role, &RoleLookupRefused{Status: response.StatusCode, Reason: reason})
	}
	answerKind, failure := fault.EnvoyStatus(fault.EnvoyRoleLookup, response.StatusCode)
	if answerKind == fault.EnvoyWithBody {
		body, cut, readErr := redact.ReadBounded(response.Body, answerBodyLimit)
		if readErr != nil {
			return "", "", unreadAnswer("look up the holder of role "+role, response.Status, readErr)
		}
		var answer listenerwire.RoleHolder
		if json.Unmarshal(body, &answer) != nil || answer.Holder == "" {
			return "", "", refused("the listener's answer names no holder: " + excerpt(body, cut))
		}
		return answer.Holder, cmp.Or(string(answer.HolderState), StateLive), nil
	}
	body, cut, readErr := redact.ReadBounded(response.Body, refusalBodyLimit)
	if answerKind == fault.EnvoyRoleRefusal {
		refusal, bodyFailure := fault.EnvoyRoleRefusalBody(fault.EnvoyRoleLookup, body, cut, readErr)
		if bodyFailure.Class == fault.Transient {
			if readErr != nil {
				return "", "", unreadAnswer("look up the holder of role "+role, response.Status, &bodyFailure)
			}
			bodyFailure.Err = fmt.Errorf("the listener's 404 is unreadable: %s", excerpt(body, cut))
			return "", "", fmt.Errorf("look up the holder of role %s: %w", role,
				&UnreadableRoleLookup{Status: response.StatusCode, Err: &bodyFailure})
		}
		switch {
		case refusal.Holder != "":
			return refusal.Holder, cmp.Or(string(refusal.HolderState), "lapsed"), nil
		case refusal.Reason == roleholder.Unclaimed:
			return "", "", nil
		}
		return "", "", refused(fmt.Sprintf("the listener's 404 names no holder and gives reason %q, not %q: %s", refusal.Reason, roleholder.Unclaimed, excerpt(body, cut)))
	}
	if failure.Class == fault.Transient {
		return "", "", fmt.Errorf("look up the holder of role %s: %w", role, &RoleLookupOutage{Status: response.StatusCode, Answer: response.Status + ": " + excerpt(body, cut)})
	}
	return "", "", refused(fmt.Sprintf("listener returned %s: %s", response.Status, excerpt(body, cut)))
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
