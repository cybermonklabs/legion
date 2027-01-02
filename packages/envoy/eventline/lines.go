package eventline

import (
	"log/slog"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	eventDurableAck = "envoy.durable_ack"
	eventMark       = "envoy.mark"
	eventWebhook    = "envoy.webhook"
	eventRoleSend   = "envoy.role_send"
	eventAPIError   = "envoy.jetstream_api_error"
)

// AckOutcome is how a program ended a delivery to a service durable.
type AckOutcome string

const (
	AckAck    AckOutcome = "ack"
	AckNak    AckOutcome = "nak"
	AckGiveUp AckOutcome = "give_up"
)

// DurableAck is the line envoy.durable_ack: how a program ended one delivery of a stored message
// to a service durable.
type DurableAck struct {
	durable       string
	streamSeq     uint64
	subject       string
	outcome       AckOutcome
	deliveryCount uint64
}

// Metadata is a delivery's JetStream metadata, in nats.go's form or in jetstream's, as a
// message's Metadata answers it: nil where its reply subject did not parse.
type Metadata interface {
	*nats.MsgMetadata | *jetstream.MsgMetadata
}

// NewDurableAck is how the durable of logical name durable ended the delivery that metadata
// describes of a message stored on subject: at metadata's stream sequence and delivery count, both
// 0 where metadata is nil, since the answer was sent all the same. The line writes the subject's
// family, never the subject.
func NewDurableAck[M Metadata](durable, subject string, metadata M, outcome AckOutcome) DurableAck {
	a := DurableAck{durable: durable, subject: subject, outcome: outcome}
	switch m := any(metadata).(type) {
	case *nats.MsgMetadata:
		if m != nil {
			a.streamSeq, a.deliveryCount = m.Sequence.Stream, m.NumDelivered
		}
	case *jetstream.MsgMetadata:
		if m != nil {
			a.streamSeq, a.deliveryCount = m.Sequence.Stream, m.NumDelivered
		}
	}
	return a
}

// Write writes the line through the process's Log.
func (a DurableAck) Write() {
	if l := installed.Load(); l != nil {
		l.write(eventDurableAck,
			slog.String("durable", a.durable),
			slog.Uint64("stream_seq", a.streamSeq),
			slog.String("subject_family", SubjectFamily(a.subject)),
			slog.String("outcome", string(a.outcome)),
			slog.Uint64("delivery_count", a.deliveryCount),
		)
	}
}

// Mark is the line envoy.mark, which only a Log writes: at its start, and once each interval after.
// It takes the next number of the sequence and names the number issued before it.
type Mark struct {
	lastLine uint64
}

func (m Mark) attrs() []slog.Attr {
	return []slog.Attr{slog.Uint64("last_line", m.lastLine)}
}

// WebhookRoute is the listener's route a webhook came in on.
type WebhookRoute string

const (
	RouteGitHub WebhookRoute = "github"
	RouteSlack  WebhookRoute = "slack"
)

// WebhookResult is what the listener did with a webhook.
type WebhookResult string

const (
	WebhookStored    WebhookResult = "stored"
	WebhookDuplicate WebhookResult = "duplicate"
	WebhookRefused   WebhookResult = "refused"
	WebhookIgnored   WebhookResult = "ignored"
)

// Observation is what the listener's record of a check run made of a delivery of it:
// cistore.DecisionNew, DecisionTransition and DecisionRepeat.
type Observation string

const (
	ObservationNew        Observation = "new"
	ObservationChange     Observation = "change"
	ObservationRedelivery Observation = "redelivery"
)

// Webhook is the line envoy.webhook: one webhook the listener took in.
type Webhook struct {
	route       WebhookRoute
	event       string
	action      string
	hook        string
	result      WebhookResult
	bodyBytes   int
	observation Observation
}

// SlackKind is the event of a Slack delivery's line, from the type of the delivery's event:
// `mention` for an app_mention and `message` for every other type, the word that the delivery's
// subject ends in.
func SlackKind(eventType string) string {
	if eventType == "app_mention" {
		return "mention"
	}
	return "message"
}

// NewWebhook is a webhook of route: event is GitHub's event or the Slack delivery's kind
// (SlackKind), action the payload's action and hook the hook's id, each empty where the
// delivery has none, and bodyBytes the size of its body. event and action are written in one fixed
// form and hook in another (webhookWord, webhookHook).
func NewWebhook(route WebhookRoute, event, action, hook string, result WebhookResult, bodyBytes int) Webhook {
	return Webhook{route: route, event: webhookWord(event), action: webhookWord(action), hook: webhookHook(hook), result: result, bodyBytes: bodyBytes}
}

// NewCheckRunWebhook is a GitHub check run the listener records, with what the record made of it.
// Only such a webhook carries an observation.
func NewCheckRunWebhook(action, hook string, result WebhookResult, bodyBytes int, observation Observation) Webhook {
	return Webhook{
		route: RouteGitHub, event: "check_run", action: webhookWord(action), hook: webhookHook(hook), result: result,
		bodyBytes: bodyBytes, observation: observation,
	}
}

const webhookOther = "other"

func webhookWord(word string) string {
	if len(word) > 64 || strings.ContainsFunc(word, func(r rune) bool { return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' }) {
		return webhookOther
	}
	return word
}

func webhookHook(hook string) string {
	if hook == "" || hook == "none" {
		return hook
	}
	if len(hook) > 20 || strings.ContainsFunc(hook, func(r rune) bool { return r < '0' || r > '9' }) {
		return webhookOther
	}
	return hook
}

// Write writes the line through the process's Log.
func (w Webhook) Write() {
	l := installed.Load()
	if l == nil {
		return
	}
	attrs := []slog.Attr{
		slog.String("route", string(w.route)),
		slog.String("webhook_event", w.event),
		slog.String("action", w.action),
		slog.String("hook", w.hook),
		slog.String("result", string(w.result)),
		slog.Int("body_bytes", w.bodyBytes),
	}
	if w.observation != "" {
		attrs = append(attrs, slog.String("observation", string(w.observation)))
	}
	l.write(eventWebhook, attrs...)
}

// RoleSendPath is the path a role message was sent on.
type RoleSendPath string

const (
	ViaPublish RoleSendPath = "publish"
	viaOutbox  RoleSendPath = "outbox"
)

// CallerClass is the kind of caller that sent a role message.
type CallerClass string

const (
	CallerSession     CallerClass = "session"
	CallerDaemon      CallerClass = "daemon"
	CallerDispatch    CallerClass = "dispatch"
	CallerService     CallerClass = "service"
	CallerSharedToken CallerClass = "shared_token"
	CallerOther       CallerClass = "other"
)

// RoleSend is the line envoy.role_send: one message sent to a role.
type RoleSend struct {
	path      RoleSendPath
	role      string
	class     CallerClass
	caller    string
	eventID   string
	roleRoute string
	actor     string
}

// NewRoleSend is a message caller, of class, sent to role on path.
func NewRoleSend(path RoleSendPath, role string, class CallerClass, caller string) RoleSend {
	return RoleSend{path: path, role: role, class: class, caller: caller}
}

// NewOutboxRoleSend is a message Dispatch's outbox sent to role for its event eventID, on behalf
// of actor, by the role route role:<role>, the route named as an issue's route and a mention name
// a role. Dispatch is its caller and its caller's class.
func NewOutboxRoleSend(role, eventID, actor string) RoleSend {
	return RoleSend{
		path: viaOutbox, role: role, class: CallerDispatch, caller: string(CallerDispatch),
		eventID: eventID, roleRoute: "role:" + role, actor: actor,
	}
}

// Write writes the line through the process's Log.
func (r RoleSend) Write() {
	l := installed.Load()
	if l == nil {
		return
	}
	attrs := []slog.Attr{
		slog.String("path", string(r.path)),
		slog.String("role", r.role),
		slog.String("caller_class", string(r.class)),
		slog.String("caller", r.caller),
	}
	if r.path == viaOutbox {
		attrs = append(attrs, slog.String("event_id", r.eventID), slog.String("role_route", r.roleRoute), slog.String("actor", r.actor))
	}
	l.write(eventRoleSend, attrs...)
}

// JetStreamAPIError is the line envoy.jetstream_api_error: the JetStream API error code a server
// answered a request with, the request's API family, and the function that handled the answer.
// Only APIError and APIErrorCode write one.
type JetStreamAPIError struct {
	family string
	code   int
	caller string
}

func (e JetStreamAPIError) attrs() []slog.Attr {
	return []slog.Attr{slog.String("family", e.family), slog.Int("code", e.code), slog.String("caller", e.caller)}
}
