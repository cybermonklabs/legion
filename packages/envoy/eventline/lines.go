package eventline

import (
	"log/slog"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// The event name of each kind of line, which a line writes as its event and its message.
const (
	eventDelivery       = "envoy.delivery"
	eventDurableAck     = "envoy.durable_ack"
	eventMark           = "envoy.mark"
	eventWebhook        = "envoy.webhook"
	eventDeregistration = "envoy.deregistration"
	eventSessionStart   = "envoy.session_start"
	eventSessionEnd     = "envoy.session_end"
	eventRoleSend       = "envoy.role_send"
	eventAPIError       = "envoy.jetstream_api_error"
)

// RecipientKind is what the recipient of a Delivery is.
type RecipientKind string

const (
	RecipientSession RecipientKind = "session"
	RecipientRole    RecipientKind = "role"
)

// DeliveryOutcome is the outcome of a Delivery: a DeliveryResult, or for an expired message the
// ExpiryReason it expired for, which the line writes as the outcome expired with that reason. So
// only the expiry carries a reason, and it always does.
type DeliveryOutcome interface {
	deliveryOutcome() (outcome, reason string)
}

// DeliveryResult is each outcome of a Delivery but the expiry.
type DeliveryResult string

const (
	DeliverySent        DeliveryResult = "sent"
	DeliveryReceived    DeliveryResult = "received"
	DeliveryDone        DeliveryResult = "done"
	DeliveryNak         DeliveryResult = "nak"
	DeliveryRedelivered DeliveryResult = "redelivered"
	DeliveryRefused     DeliveryResult = "refused"
	DeliveryDeadLetter  DeliveryResult = "dead_letter"
	DeliveryGap         DeliveryResult = "gap"
)

func (r DeliveryResult) deliveryOutcome() (string, string) { return string(r), "" }

// ExpiryReason is why a message expired, and so the outcome of its Delivery.
type ExpiryReason string

const (
	ExpiredKeptHour      ExpiryReason = "kept_hour"
	ExpiredStreamRemoved ExpiryReason = "stream_removed"
	ExpiredSessionGone   ExpiryReason = "session_gone"
)

func (r ExpiryReason) deliveryOutcome() (string, string) { return "expired", string(r) }

// Delivery is the line envoy.delivery: an outcome of the delivery of one stored message to one
// recipient (NewDelivery), or of many messages to one session at once (NewDeliveries).
type Delivery struct {
	many          bool
	streamSeq     uint64
	messages      uint64
	subject       string
	recipientKind RecipientKind
	recipient     string
	outcome       DeliveryOutcome
	deliveryCount uint64
}

// NewDelivery is the outcome of the delivery of the message at streamSeq, stored on subject, to
// recipient, at its deliveryCount-th delivery. The line writes the subject's family, never the
// subject.
func NewDelivery(streamSeq uint64, subject string, kind RecipientKind, recipient string, outcome DeliveryOutcome, deliveryCount uint64) Delivery {
	return Delivery{
		streamSeq: streamSeq, subject: subject, recipientKind: kind, recipient: recipient,
		outcome: outcome, deliveryCount: deliveryCount,
	}
}

// NewDeliveries is the outcome of messages messages owed to session at once, such as those its
// consumer held when it was deleted.
func NewDeliveries(session string, messages uint64, outcome DeliveryOutcome) Delivery {
	return Delivery{many: true, messages: messages, recipientKind: RecipientSession, recipient: session, outcome: outcome}
}

// Write writes the line through the process's Log.
func (d Delivery) Write() {
	l := installed.Load()
	if l == nil {
		return
	}
	outcome, reason := d.outcome.deliveryOutcome()
	attrs := make([]slog.Attr, 0, 7)
	if d.many {
		attrs = append(attrs, slog.Uint64("messages", d.messages))
	} else {
		attrs = append(attrs, slog.Uint64("stream_seq", d.streamSeq), slog.String("subject_family", SubjectFamily(d.subject)))
	}
	attrs = append(attrs,
		slog.String("recipient_kind", string(d.recipientKind)),
		slog.String("recipient", d.recipient),
		slog.String("outcome", outcome),
	)
	if reason != "" {
		attrs = append(attrs, slog.String("reason", reason))
	}
	if !d.many {
		attrs = append(attrs, slog.Uint64("delivery_count", d.deliveryCount))
	}
	l.write(eventDelivery, attrs...)
}

// AckOutcome is how a program ended a delivery to a service durable.
type AckOutcome string

const (
	AckAck    AckOutcome = "ack"
	AckNak    AckOutcome = "nak"
	AckTerm   AckOutcome = "term"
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

// Mark is the line envoy.mark, which only a Log writes: at its start, or for the listener at the
// registration of its roles held (RegisterRolesHeld), and once each interval after. It takes the
// next number of the sequence and names the number issued before it, and the listener's carries
// the roles it holds.
type Mark struct {
	lastLine   uint64
	rolesHeld  int
	holdsRoles bool
}

func (m Mark) attrs() []slog.Attr {
	if !m.holdsRoles {
		return []slog.Attr{slog.Uint64("last_line", m.lastLine)}
	}
	return []slog.Attr{slog.Uint64("last_line", m.lastLine), slog.Int("roles_held", m.rolesHeld)}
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

// NewWebhook is a webhook of route: event is GitHub's event or the Slack delivery's kind
// (contracts.SlackKind), action the payload's action and hook the hook's id, each empty where the
// delivery has none, and bodyBytes the size of its body. event and hook are written in their fixed
// forms (webhookEvent, webhookHook).
func NewWebhook(route WebhookRoute, event, action, hook string, result WebhookResult, bodyBytes int) Webhook {
	return Webhook{route: route, event: webhookEvent(event), action: action, hook: webhookHook(hook), result: result, bodyBytes: bodyBytes}
}

// NewCheckRunWebhook is a GitHub check run the listener records, with what the record made of it.
// Only such a webhook carries an observation.
func NewCheckRunWebhook(action, hook string, result WebhookResult, bodyBytes int, observation Observation) Webhook {
	return Webhook{
		route: RouteGitHub, event: "check_run", action: action, hook: webhookHook(hook), result: result,
		bodyBytes: bodyBytes, observation: observation,
	}
}

// webhookOther is the event or hook a line writes for a value outside its fixed form.
const webhookOther = "other"

// webhookEvent is event in its fixed form: lower-case letters, digits and _, at most 64 bytes, as
// GitHub's event names and Slack's kinds are, and other for any other value. GitHub's event comes
// from a header its signature does not cover, so a signed body sent again with another header
// would choose the text of the line.
func webhookEvent(event string) string {
	if len(event) > 64 || strings.ContainsFunc(event, func(r rune) bool { return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' }) {
		return webhookOther
	}
	return event
}

// webhookHook is hook in its fixed form: empty, none, or a hook id of at most 20 digits, a uint64's
// most, and other for any other value, since it too comes from a header the signature does not
// cover.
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

// DeregistrationResult is how the listener answered a deregistration.
type DeregistrationResult string

const (
	DeregistrationDeleted               DeregistrationResult = "deleted"
	DeregistrationKeptAnotherInstance   DeregistrationResult = "kept_another_instance"
	DeregistrationKeptLaterRegistration DeregistrationResult = "kept_later_registration"
	DeregistrationKeptLostRace          DeregistrationResult = "kept_lost_race"
	DeregistrationRefused               DeregistrationResult = "refused"
	DeregistrationUnavailable           DeregistrationResult = "unavailable"
)

// DeregistrationCaller is who asked for a deregistration.
type DeregistrationCaller string

const (
	DeregistrationByDaemonCleanStop DeregistrationCaller = "daemon_clean_stop"
	DeregistrationBySession         DeregistrationCaller = "session"
)

// Deregistration is the line envoy.deregistration: one deregistration of a session.
type Deregistration struct {
	result     DeregistrationResult
	caller     DeregistrationCaller
	callerGone bool
}

// NewDeregistration is a deregistration caller asked for, answered with result, and whether the
// caller had gone before the answer. A caller's going changes no result: the listener carries out
// a stop whose caller has gone.
func NewDeregistration(result DeregistrationResult, caller DeregistrationCaller, callerGone bool) Deregistration {
	return Deregistration{result: result, caller: caller, callerGone: callerGone}
}

// Write writes the line through the process's Log.
func (d Deregistration) Write() {
	if l := installed.Load(); l != nil {
		l.write(eventDeregistration, slog.String("result", string(d.result)), slog.String("caller", string(d.caller)),
			slog.Bool("caller_gone", d.callerGone))
	}
}

// SessionStart is the line envoy.session_start: a session that started by registering.
type SessionStart struct {
	session string
}

// NewSessionStart is the start of session.
func NewSessionStart(session string) SessionStart {
	return SessionStart{session: session}
}

// Write writes the line through the process's Log.
func (s SessionStart) Write() {
	if l := installed.Load(); l != nil {
		l.write(eventSessionStart, slog.String("session", s.session), slog.String("how", "registered"))
	}
}

// SessionEndHow is how a session ended.
type SessionEndHow string

const (
	SessionEndCleanStop SessionEndHow = "clean_stop"
	SessionEndReaped    SessionEndHow = "reaped"
	SessionEndLapsed    SessionEndHow = "lapsed"
)

// SessionEnd is the line envoy.session_end: a session that ended.
type SessionEnd struct {
	session string
	how     SessionEndHow
}

// NewSessionEnd is the end of session.
func NewSessionEnd(session string, how SessionEndHow) SessionEnd {
	return SessionEnd{session: session, how: how}
}

// Write writes the line through the process's Log.
func (s SessionEnd) Write() {
	if l := installed.Load(); l != nil {
		l.write(eventSessionEnd, slog.String("session", s.session), slog.String("how", string(s.how)))
	}
}

// RoleSendPath is the path a role message was sent on.
type RoleSendPath string

const (
	ViaPublish  RoleSendPath = "publish"
	ViaSend     RoleSendPath = "send"
	ViaCoreLane RoleSendPath = "core_lane"
	// viaOutbox is NewOutboxRoleSend's alone, which gives it the keys only that path carries.
	viaOutbox RoleSendPath = "outbox"
)

// CallerClass is the kind of caller that sent a role message.
type CallerClass string

const (
	CallerSession        CallerClass = "session"
	CallerDaemon         CallerClass = "daemon"
	CallerDispatch       CallerClass = "dispatch"
	CallerService        CallerClass = "service"
	CallerSharedToken    CallerClass = "shared_token"
	CallerCoreUnverified CallerClass = "core_unverified"
	CallerOther          CallerClass = "other"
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
