// Package notify is the daemon's client for the Envoy listener: it publishes persisted workflow
// notices through its publish route, sends the answer loop's direct messages in a stopped agent's
// name (Send), reads a role's holder through its role route, and ends a session's registration
// through its session route.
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

// listenerServer is how a request's error names the Envoy listener when its address does not parse
// (redact.RequestError). envoy_url can carry a user name and a password, and a dial's or a
// resolver's error names the host, which is a password's tail when it holds an unencoded "@": every
// request that got no answer is named through redact.RequestError, which unwraps to the request's
// own error.
const listenerServer = "the Envoy listener"

// refusalBodyLimit bounds how much of a refused publish's body the error carries: the listener
// answers `{"error": ...}` (packages/envoy/cmd/listener/api.go writeJSONError).
const refusalBodyLimit = 4096

// ErrNoHolder is a role publish the listener refused because no live session holds the role: nobody
// claimed it, or its holder's registration lapsed past the gone horizon (writeRoleHolderError,
// packages/envoy/cmd/listener/api.go). Every listener release answers it, 404 with one of the
// shared no-holder reasons (roleholder.IsNoHolderReason). It is the ordinary state before a
// role's session claims it, not a broken publish path, so a caller can hold what it published
// until one does. Publish returns it only for a 404 whose body names one of those reasons; any
// other 404, such as a route an older listener lacks, is a plain refusal.
var ErrNoHolder = errors.New("no live session holds the role")

// ErrHolderUnresponsive is a role publish the listener refused 404 `holder_lapsed` naming a holder
// whose `holder_state` is `unresponsive`: its last registration is past the listener's live window
// but still inside its gone horizon, so the session is not dead. It keeps its role claim and its
// issue claims, nothing is released for it and no replacement is started, and a box under load is
// the ordinary cause (dispatch://INFRA-392). The caller holds what it published and sends it
// again rather than acting on a death: the session answers for itself once its heartbeats land.
var ErrHolderUnresponsive = errors.New("the role's holder is unresponsive")

// ReasonHolderLapsed is the listener's 404 reason for a role whose holder is past its live window,
// and StateUnresponsive the `holder_state` it carries while that holder is inside the gone horizon
// (writeRoleHolderError, packages/envoy/cmd/listener/api.go). A 404 that names no `holder_state` is
// an older listener's, whose lapsed holder is no holder at all. StateLive is the `holder_state` of
// the 200 a live holder gets (listenerwire.RoleHolder), which RoleHolder also answers for a 200 of
// an older listener that names no state. ReasonHolderLapsed is the shared reason itself
// (roleholder.HolderLapsed), so the daemon's reading of the wire word and the listener's writing of
// it cannot drift. StateUnresponsive comes from fault.EnvoyUnresponsive, so the publisher, the
// outbox's controller notice and the controller's liveness probe read one copy of that value.
const (
	ReasonHolderLapsed = roleholder.HolderLapsed
	StateLive          = "live"
	StateUnresponsive  = fault.EnvoyUnresponsive
)

// The reasons of a role publish the listener answers 504 (ErrNotDelivered). ReasonReceiptTimeout
// says the last forward reached the NATS server and the holder's session sent no receipt for it,
// which a holder that stopped running while its registration lives gives; ReasonDeliveryFailed
// says the listener found no live holder to forward to, could not read the role or session in
// time, or could not show that a forward reached the server, which a hub that is down gives.
const (
	ReasonReceiptTimeout = fault.EnvoyReceiptTimeout
	ReasonDeliveryFailed = fault.EnvoyDeliveryFailed
)

// ErrNotDelivered is a role publish the listener answered 504: it forwarded the message to the
// role's holder, or tried to, and the holder's session did not confirm it within the listener's
// delivery window (publishDeliveryWindow, packages/envoy/cmd/listener/confirmed.go). Reason is
// ReasonReceiptTimeout or ReasonDeliveryFailed; Holder is the session the listener last resolved,
// "" when it resolved none; EventID names the envelope it forwarded. Only a listener
// that confirms a role message before it answers gives it. An earlier listener answers 200 once
// the NATS server took the message and reports a forward that then fails as a role-lane exception
// (notifications.envoy.exceptions.notifications.role.*), so a caller that acts on this answer
// still has to hear those reports while such a listener runs. A 504 without one of the two
// reasons is a plain refusal, never ErrNotDelivered.
type ErrNotDelivered struct {
	Reason  string
	Holder  string
	EventID string
}

func (e ErrNotDelivered) Error() string {
	return fmt.Sprintf("the role's holder %q did not confirm event %s (%s)", e.Holder, e.EventID, e.Reason)
}

// ErrRefusedByHolder is a role publish the listener answered 403 with reason "capability": the
// role's holder, the session Holder names, does not advertise the delivery mode of the payload, or
// the mode cannot be read unambiguously, so the listener forwarded nothing. Sending it again
// changes nothing until another session holds the role. Only a listener that confirms a role
// message before it answers gives it; an earlier listener's role lane drops such a message after
// its 200 without a report.
type ErrRefusedByHolder struct {
	Holder string
}

func (e ErrRefusedByHolder) Error() string {
	return fmt.Sprintf("the role's holder %q does not advertise the delivery mode", e.Holder)
}

// ErrPublishDenied is a role publish the listener answered 403 because the NATS server refused the
// forward under the listener's own publish permissions, so the listener forwarded nothing: its body's
// error opens with listenerwire.PublishDeniedPrefix.
// Message is that error, which names the subject the grant does not cover; it is bounded by
// refusalBodyLimit as the refusal is. Sending it again changes nothing until an operator changes the
// listener's grant. Any other 403 (one whose error does not open with the prefix, or whose body is
// not JSON, as a proxy in front of the listener could write) stays a plain refusal, which
// FinalRefusal reads by its status.
type ErrPublishDenied = fault.EnvoyPublishDenied

// ErrMessageRefused is a publish the listener answered 400 or 413 with an error of its own
// ({"error": ...}, writeJSONError and writeNATSError, packages/envoy/cmd/listener/api.go): it
// refused the message itself before it stored anything, a field or a topic it does not take (400)
// or a message larger than NATS takes whole (413), and it answers the same message the same way
// however often it is sent. Status is the answer's status and Message its error, bounded by
// refusalBodyLimit as the refusal is. A 400 or 413 whose body is not such an error, as a proxy in
// front of the listener could write, stays a plain refusal, which FinalRefusal reads by its status.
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

// RoleTopicPrefix is the Envoy subject a role token is reached on (ROLE_TOPIC_PREFIX,
// packages/contracts/src/subject.ts): a notice goes to its architect's, a review-stuck notice names
// its reviewer's, so the architect need not build it, and every controller notice goes to the
// project's controller's (claim.ControllerToken), once the registered controller session holds
// that role live (the daemon's outbox, controllerNotice, lists what it carries). The listener
// resolves a role at the publish itself: a publish without keep is stored for the role's live
// holder alone, on that session's own agent subject, so a notice reaches whichever session holds
// the role and never one that has stopped following a topic.
const RoleTopicPrefix = core.RoleTopicPrefix

// StateTopic is the topic of the project's state events (legionStateSubject,
// packages/contracts/src/subject.ts). The daemon publishes there the events of each transaction it
// committed that queued state events, in sequence order, in one message or, past the message bound,
// in several (legionStateMessage, packages/contracts/src/legion-api.ts; the outbox's stateEvents
// executor splits them): each change of what Dispatch observes of an issue (its phase, generation,
// tree, slot, waitingOn, stepRole or a role's claim; a move from one step of the deployment to
// another moves stepRole and no phase), each move of one step's design-gate answer (designGate,
// which Dispatch does not observe), each change of the admission block, and the boot event that
// opens each run. Dispatch reads it from a durable of its own and writes its observations from it.
// token is the project token panes are told as LEGION_PROJECT
// (packages/pi-legion/src/controller-session.ts), never the Dispatch project key, which each
// message carries itself.
func StateTopic(token string) string {
	return "notifications.legion." + token + ".state"
}

func WorkerTopic(token string) string {
	return "notifications.legion." + token + ".worker"
}

// Publisher delivers a notice to one listener topic. Publish asks the listener to keep nothing
// for a role no live session holds, and answers the session the listener stored the message for:
// the holder its 200 names (listenerwire.PublishResponse.Holder), "" where the answer names none -
// a topic that is no role's, or a listener that names no holder. PublishKept asks it to keep the
// message for the role's next holder, says whether it did, and answers the holder a delivered one
// was stored for as Publish does, "" for a kept one.
type Publisher interface {
	Publish(ctx context.Context, topic, message string, payload any, dedupeKey string) (holder string, err error)
	PublishKept(ctx context.Context, topic, message string, payload any, dedupeKey string) (kept bool, holder string, err error)
}

// HTTPPublisher calls the Envoy listener's publish route.
type HTTPPublisher struct {
	baseURL string
	token   string
	client  *http.Client
}

// New creates a publisher for one Envoy listener. token is the listener's bearer
// (`envoy_token_file`), sent on every publish; "" sends none, for a listener that requires none.
func New(baseURL, token string) *HTTPPublisher {
	return &HTTPPublisher{baseURL: strings.TrimRight(baseURL, "/"), token: token, client: &http.Client{Timeout: requestTimeout}}
}

// NewWithTransport creates a publisher for one Envoy listener whose every request goes through
// transport, which presents the daemon's credential: its own broker token, `Authorization: DPoP`
// beside a proof of the request's URL (cipherclient.NewTokenTransport), where the daemon holds no
// Envoy bearer (config.Config.ListenerPresentsBrokerToken). The publisher sets no Authorization of
// its own. It follows no redirect: a 3xx is the listener's answer, read as every other answer that
// is not the route's is, so the token and a proof of it are sent to the listener's URL and to no
// URL a redirect names.
func NewWithTransport(baseURL string, transport http.RoundTripper) *HTTPPublisher {
	return &HTTPPublisher{baseURL: strings.TrimRight(baseURL, "/"), client: &http.Client{
		Timeout: requestTimeout, Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Publish posts the listener envelope that preserves the outbox row's idempotent delivery key.
//
// It sends keep: false, so the listener keeps nothing for a role no live session holds, and its
// 404 for a role nobody holds is ErrNoHolder. PublishKept is the other choice: it asks the
// listener to keep the message for the role's next live holder. It answers the session the
// listener's 200 names as the holder it stored the message for (storedFor).
func (p *HTTPPublisher) Publish(ctx context.Context, topic, message string, payload any, dedupeKey string) (string, error) {
	answer, err := p.publish(ctx, topic, message, payload, dedupeKey, false)
	return answer.holder, err
}

// PublishKept posts the envelope as Publish does, but with keep: true: a role message that no
// live session holds the role for is kept on the role's kept lane for one hour and handed to the
// role's next live holder. The listener says a sender tells its answers apart by status alone
// (roleSend.kept, packages/envoy/cmd/listener/confirmed.go), and this reads them so:
//
//   - 200 is a live holder that took the message: not kept, and no error.
//   - 202 is a message the listener kept: kept, and no error, the listener being its keeper. The
//     listener of cybermonklabs/legion#4079 keeps it whether nobody claims the role (kept_reason
//     unclaimed) or its claim's holder is not live (holder_lapsed); a listener before #4079 keeps
//     it only for a role nobody claims, the kept lane sjawhar/legion#2588 shipped.
//   - 404 holder_lapsed is what a listener before #4079 answers a claim whose holder is not live
//     — the claim a released role leaves standing until the listener's reaper frees it — keeping
//     nothing, as it answers keep: false: ErrHolderUnresponsive for a holder_state of
//     unresponsive, and ErrNoHolder for any other state, gone among them.
//   - 404 unclaimed or holder_lapsed is also what a listener that keeps nothing for a publish
//     naming no source session answers a role no live session holds, since no notice of an expired
//     copy could reach the sender; this publisher names none, so against such a listener this is
//     the answer for every role with no live holder, read as above (ErrNoHolder or
//     ErrHolderUnresponsive), and the caller is the message's keeper.
//   - Every other answer is the error Publish makes of it.
//
// A repeat of the same dedupe key while its copy is still on the lane inside its hour is answered
// with that copy and stores nothing new. Once the listener has handed the copy to the role's
// holder, a repeat — a caller's retry after a 202 it never read — is forwarded again, so a kept
// publish reaches its holder at least once, and can reach it twice.
func (p *HTTPPublisher) PublishKept(ctx context.Context, topic, message string, payload any, dedupeKey string) (bool, string, error) {
	answer, err := p.publish(ctx, topic, message, payload, dedupeKey, true)
	return answer.kept, answer.holder, err
}

// published is what a publish the listener accepted says (HTTPPublisher.publish): whether the
// listener kept the message rather than delivering it, and the holder it stored a delivered one for.
type published struct {
	kept   bool
	holder string
}

// publish is the one body of Publish and PublishKept: it posts the envelope with keep as the
// request's keep field, and answers what the listener's acceptance said (published). Only a publish
// that asked to keep reads a 202 as kept; every other answer that is not a 200 is the refusal it
// maps to (publishRefusal). Each publish sends handoff: false (listenerwire.MessageBody.Handoff),
// so the listener never hands a notice to a stopped agent's daemon (optedOutOfHandoff,
// packages/envoy/cmd/listener): a handed-off notice would answer 200, and an owner-step that the
// owner's own turn never heard would then read as told (the outbox's ownerStepTold).
func (p *HTTPPublisher) publish(ctx context.Context, topic, message string, payload any, dedupeKey string, keep bool) (published, error) {
	// The listener carries a payload as a JSON document in a string
	// (listenerwire.MessageBody.Payload); an object there is refused as invalid JSON.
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
		// Part of a refusal is no refusal: which one it was, a role nobody holds among them,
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

// storedFor is the session a publish's 200 names as the holder the listener stored the message
// for (listenerwire.PublishResponse.Holder, the listener's roleSend.delivered), read within
// answerBodyLimit. It is "" for an answer that names none - a topic that is no role's, and a
// listener that does not say - and for a body that cannot be read whole or does not decode: the
// 200 itself says the listener took the message, so only its recipient is unknown, and no caller
// sends a message again for that.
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

// publishRefusal keeps the publisher's typed errors and the original message, which carries the
// answer's status and code (ErrPublishRefused). A 409 that carries the code
// listenerwire.CodeStreamRefused (fault.EnvoyStreamRefusedCode) is the listenerwire.APIError of a
// message the stream refuses however often it is sent, which only a listener that tells the
// stream's refusal apart answers: ErrStreamRefused.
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

// SessionDeleted is what the listener did with a conditional clean stop: Deleted is false only
// for a registration the listener kept because the condition the stop carried refused it, and
// Reason is the listener's own words for why (listenerwire.DeleteSessionResponse,
// packages/envoy/cmd/listener/api.go). A listener of an earlier release, which judges no
// condition and answers 200 with no body, deleted the registration and says nothing, which reads
// as Deleted with an empty Reason.
type SessionDeleted struct {
	Deleted bool
	Reason  string
}

// SessionRegistration is what the listener's registry holds for one session id at the moment it
// was read (GET /v1/registry/<session_id>?view=registration, listenerwire.SessionRegistration).
// Registered is false for the 404 that route answers: a listener carrying that selector writes it
// only where the session bucket holds no record at all, and one predating it writes it for a
// record past the gone horizon as well, since the full answer it falls back to still judges the
// record's state. ClientInstanceID names the client process whose registration it is, empty for
// an entry a client predating that field wrote and for every answer a listener predating the
// field gives, and LastSeen is that registration's own write in unix milliseconds.
type SessionRegistration struct {
	Registered       bool
	ClientInstanceID string
	LastSeen         int64
}

// answerBodyLimit bounds the body of a listener's answer this client decodes (a 200):
// ReadSessionRegistration's entry, RoleHolder's live holder, and the session a publish's 200 says
// it stored the message for (storedFor). It is deliberately not
// refusalBodyLimit, which bounds an error body. A listener that predates the registration view
// selector ignores it and answers the whole session row — its topics, its roles, its
// capabilities — and a role lookup's 200 carries the holder's title, dir and capabilities; nothing
// bounds a long-lived session's topic count or capability list, so an answer cut off at 4 KiB would
// fail to decode, and the stop of exactly the busiest sessions would be reported as a read that
// failed and send no delete at all, and a forget the role lookup admits would be refused as a
// lookup the listener never answered. It is bounded at all because the read drains the body, so
// the connection is reused for the call that follows rather than dropped mid-answer, and an
// unbounded read of a body this daemon did not write is memory it cannot refuse. 1 MiB is far past
// the largest answer the listener writes and far short of a body that could cost the daemon
// anything.
const answerBodyLimit = 1 << 20

// ReadSessionRegistration reads what the listener's registry holds for session, the read the
// daemon's clean stop makes before it deletes anything: the delete it then sends names the
// client instance the entry carries, so it can only take that process's registration and never
// its successor's (DeleteSession).
//
// The read asks include=unresponsive and view=registration together: view=registration is what a
// listener carrying it answers from the session bucket alone, cheaply and whatever state the
// record is in, while include=unresponsive is what a listener predating the selector needs in
// order to answer a record past its live window at all — it ignores the unknown selector and
// answers the full row, which carries no client_instance_id, so against that listener the stop
// rests on the moment alone. Which probe judged the death decides whether that matters: the one
// the shim's closing stream starts reads the record moments after the death, while it is still
// live, while the resync tick's can be a probe interval later, past the live window, and it is
// for the second that include=unresponsive is sent at all.
//
// A 404 is no failure and no error: there is no registration for the stop to name, which is the
// outcome the stop wanted, and Registered is false. Every other status is an error naming what
// the listener said, as a refused delete is, and the caller then sends nothing (sessionStop.send
// in packages/daemon/internal/daemon/daemon_sessions.go says why).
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
		// Read whole within answerBodyLimit and then unmarshalled, rather than decoded off the
		// stream: the read drains the body, so this connection is reused for the delete that
		// follows.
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

// RoleHolder reads the session the listener names as role's holder, with that holder's state (GET
// /v1/roles/<role>, roleGetHandler and writeRoleHolderError in packages/envoy/cmd/listener): on the
// 200 the live holder, its state `live`; on the 404 of a lapsed holder, that holder and its
// `holder_state`, `unresponsive` or `gone`, since the claim stands until the role claim reaper
// takes it, or `lapsed` where an older listener names no state; on the 404 of a role no claim
// names, reason roleholder.Unclaimed, no holder at all. A 200 is read within answerBodyLimit, an
// error body within refusalBodyLimit. Every other answer is an error, which the caller reads as
// an answer it does not have: the daemon's forget of a session its claim does not hold refuses on
// one, and on every holder it names that is that session (supervise.Deps.RoleHolder). A 200 that
// names no holder, a readable 404 naming no holder under a reason other than unclaimed, and a
// non-outage status other than 200 or 404 are *RoleLookupRefused, a fault an operator fixes.
// An unreachable listener and an interrupted body read (unreadAnswer) are plain errors, an
// unreadable 404 is an *UnreadableRoleLookup, and every listener outage status
// (listenerwire.Outage, which says where each comes from) is a *RoleLookupOutage, which carries
// the status: asking again can clear each of them, and a caller that waits on one bounds the wait
// itself. The listener answers from a direct get of its role-claim bucket, which a lagging copy of
// the bucket can answer for the milliseconds after a claim write: the race any read of the bucket
// has, and a forget made on such an answer is no worse than one made a moment earlier.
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

// RoleLookupRefused is a role lookup that needs an operator to correct the fault, not a wait.
// It includes a wrong bearer (401, 403), an unreadable claim record (500), a 200 that names no
// holder, and a readable 404 that names neither a holder nor the reason unclaimed.
// Status is the answer's HTTP status and Reason describes what was wrong with the answer.
type RoleLookupRefused struct {
	Status int
	Reason string
}

func (e *RoleLookupRefused) Error() string {
	return fmt.Sprintf("the Envoy listener refuses the role lookup (status %d): %s", e.Status, e.Reason)
}

// UnreadableRoleLookup carries the status of a 404 whose body gives no role verdict.
// It wraps the transient classification so callers still wait for a readable answer.
type UnreadableRoleLookup struct {
	Status int
	Err    *fault.Error
}

func (e *UnreadableRoleLookup) Error() string { return e.Err.Error() }
func (e *UnreadableRoleLookup) Unwrap() error { return e.Err }

// RoleLookupOutage is a role lookup the listener, or a server in front of it, answered with an
// outage status (listenerwire.Outage, which says where each comes from, and which the transient
// row of fault.EnvoyRoleLookup matches), which asking again a little later can clear
// (RoleHolder). Status is the answer's HTTP status, so a caller that waits out only some of those
// statuses can tell which one it got, and Answer is the answer's status line and an excerpt of
// its body, which the error names.
type RoleLookupOutage struct {
	Status int
	Answer string
}

func (e *RoleLookupOutage) Error() string { return "listener returned " + e.Answer }

// excerpt is body as an error names it, where cut says whether its read was cut
// (redact.ReadBounded): trimmed, and no longer than refusalBodyLimit. The body is the listener's,
// so it is cut only once the URL rule has read it: redact.Read drops the run a read that was cut
// stopped inside where it holds a "://", as a URL whose "@" was never read does, and redact.Bytes
// cuts what the rule leaves where that is longer than refusalBodyLimit, as only a 200's body read
// to answerBodyLimit can be.
func excerpt(body []byte, cut bool) string {
	text := redact.Read(string(body), cut)
	if len(text) > refusalBodyLimit {
		text, _ = redact.Bytes(text, refusalBodyLimit)
	}
	return strings.TrimSpace(text)
}

// unreadAnswer is a listener answer of status whose body could not be read to its end (err), for
// the call what names: a connection reset mid-body, or the caller's deadline between the headers
// and the body. What the listener said is unknown, so it is a plain error that asking again can
// clear, never a refusal or an outcome read from part of a body (RoleHolder, Publish,
// DeleteSession).
func unreadAnswer(what, status string, err error) error {
	return fmt.Errorf("%s: the listener answered %s, and its answer could not be read to its end: %w", what, status, err)
}

// DeleteConditions is what one clean stop of the session of a role whose process has ended — a
// death a probe judged, or a suspension's stop — holds under, and where this daemon's code argues
// the rule in full: its other comments point here.
//
// The delete must take the ended process's registration and never the registration a relaunch of
// the same claim writes under the same session id — the relaunch of a death in the same decision,
// or a later wake's resume of a suspended claim — so it carries both conditions at once. The
// listener keeps the entry when either refuses it (session.DeleteConditions.keeps,
// packages/envoy/internal/session/delete.go), so neither widens what the other admits; each is
// there to make the other's weakness bearable.
//
// NotRegisteredAfter is the moment the machine told the daemon the process had ended — its probe
// judged it gone, or the runtime's stop of a suspension returned — and rides as
// if_not_registered_after with nothing subtracted from it. Either comes after the process's last
// heartbeat, so on clocks that agree the listener stamped that heartbeat at or before this moment
// and the registration goes; a listener clock ahead of this daemon's by more than the time between
// that heartbeat and the moment keeps it. A moment dated earlier, to cover a clock, puts that
// heartbeat after it and refuses the stop that is owed, because UpdatedAt is the listener's own
// stamp at every write (packages/envoy/internal/session/registry.go) and tells an ended process's
// heartbeat from a successor's registration not at all.
//
// ClientInstanceID is the id the entry itself carried when the stop read it
// (ReadSessionRegistration), and names that one client process, which no comparison of moments
// can. It is what makes carrying the moment undated safe: where the read answered the ended
// process's own entry, a relaunch's registration is refused by its own identity, whatever the
// daemon's clock and the listener's say about the moment. Where the read was answered after the
// relaunch had registered, the id handed back is the successor's and only the moment keeps that
// registration — the listener judges both at the revision it deletes, under its own
// compare-and-swap (session.SessionRegistry.DeleteIf), so what is stored when the delete lands
// decides it, whatever this daemon knew when it sent it. Against a listener that answers no
// client_instance_id at all the id is empty and the moment judges alone, which is the whole of
// the condition until that listener is upgraded.
//
// An empty ClientInstanceID is left out of the request rather than sent empty: the listener
// compares no instance for an empty value as for an absent one (session.InstanceMatches), so the
// two are the same delete and the shorter query states only what the stop really holds.
type DeleteConditions struct {
	ClientInstanceID   string
	NotRegisteredAfter time.Time
}

// DeleteSession removes session's registration from the listener's registry (DELETE
// /v1/sessions/<session>), the clean stop the daemon sends for a Legion role whose agent process
// has ended, found dead or stopped by a suspension. The listener then reads the session `gone` at
// once rather than at the end of its live window, so its issue claims are free without the wait a
// stopped process would otherwise cost (dispatch://INFRA-392), and a message to it raises the wake
// rather than being stored for a session nothing reads. The role claim it held stays until the listener's role claim reaper
// finds the claim unanswered for the live window (store.Registry.ClaimRenewedWithin). A
// registry that holds no record for the session answers 404: it is already gone, which is the
// outcome asked for, so that is no failure.
//
// The two conditions it carries, and why neither alone would do, are on DeleteConditions.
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
		// Only an answer that says whether it deleted is read as one: a 200 with no body at
		// all is the unconditional delete of a listener that judges no condition, which
		// removed the registration, and so is any other body this route never writes. A body
		// that could not be read to its end is neither: it may have said the listener kept the
		// registration, so what the stop did is unknown (unreadAnswer).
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

// Message is a direct message sent in an agent's name: to Target's session, from SourceSession,
// in reply to the envelope InReplyTo names, with IdempotencyKey the listener scopes its dedupe key
// by (`agent.<target>.<key>`), so a re-send of the same message is a repeat the stream keeps once.
//
// LiveOnly is a message for a session that is running now and for nobody else: it carries
// `"handoff": false`, so a listener that finds no live session does not hand it to that agent's
// daemon. The answer loop sends one when it has an answer for an agent whose claim started since
// the listener handed that answer back, so the running agent gets it live and a race that stopped
// it again never ends in a message handed round again.
type Message struct {
	Target         string
	SourceSession  string
	Text           string
	InReplyTo      string
	IdempotencyKey string
	LiveOnly       bool
}

// Send posts m through the listener's direct-message route (POST /v1/messages/send, sendHandler in
// packages/envoy/cmd/listener/api.go) as source `agent`. Its answer is read by the Envoy failure
// policy's envoy_message_send row (fault.EnvoyMessageSend): a 4xx answer, such as the listener's
// 404, is ErrRefused, since sending it again is refused again. A 408 and a 429 are not: each is an
// outage (listenerwire.Outage), which a later send may outlast, as RoleHolder reads them.
//
// Unlike Publish it carries no `"handoff": false`, unless m is LiveOnly, so the listener hands a
// message to a stopped target to that target's own daemon (handOffToLegion). That daemon may be
// the caller's own, which would read the message as one from an agent to answer. So a caller must
// mark each message it sends this way, and its daemon must read that mark before it answers
// anything: a marked message is never answered and reaches the target agent's conversation
// instead. The mark is relied on rather than the field, because the message must reach a stopped
// target.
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

// ErrRefused is a message the listener refused for good (Send's 4xx that is no outage).
var ErrRefused = errors.New("the listener refused the message")
