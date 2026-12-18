// Package notice is the notice core. It decides each notice from its recipient, the state of the
// recipient's role holder and the clock: it delivers the notice to the recipient; it sends the
// notice to the project's controller at once when the recipient cannot take it, and when it reached
// no session within Envoy's keep; it writes an upgrade notice its recipient cannot take on its issue
// with one alert and sends the controller no copy; and it writes a notice the controller cannot take
// into the project's outage item. The daemon holds no obligation for a notice.
//
// It is the Go copy of Cores/Notice/Step.lean's step, field for field and effect for effect, so it
// keeps what Cores/Notice/Proofs.lean proves of that step. Like every core it reads no clock,
// database, network or random source and starts no goroutine; the runner applies each event and
// carries out its effects. Step returns nil for each list it empties and for no effects.
//
// Ids and roles are compared for equality alone, and the notices keep the order they came in, so a
// one-to-one map from the strings onto the model's numbers gives the same behaviour. Go's int64 sums
// equal the model's while 0 <= Keep, every event's At is in [0, MaxInt64-Keep], and no notice is
// published MaxInt64 times.
package notice

import (
	"encoding/json"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// Target is whom a notice goes to: a role its producer names, or the project's controller.
// RoleTarget and ControllerTarget build the only two shapes.
type Target struct {
	controller bool
	role       string
}

func RoleTarget(role string) Target { return Target{role: role} }

var ControllerTarget = Target{controller: true}

// Controller says whether t is the project's controller.
func (t Target) Controller() bool { return t.controller }

// Role is the role t names, "" for the controller.
func (t Target) Role() string { return t.role }

type targetJSON struct {
	Controller bool   `json:"controller,omitempty"`
	Role       string `json:"role,omitempty"`
}

func (t Target) MarshalJSON() ([]byte, error) {
	return json.Marshal(targetJSON{Controller: t.controller, Role: t.role})
}

// UnmarshalJSON refuses a target that names both the controller and a role.
func (t *Target) UnmarshalJSON(b []byte) error {
	var v targetJSON
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	if v.Controller && v.Role != "" {
		return fmt.Errorf("a notice target names the controller and the role %q", v.Role)
	}
	*t = Target{controller: v.Controller, role: v.Role}
	return nil
}

// Kind is Upgrade for R42's upgrade exception, a held stale-plugin refresh or a pod notice, and
// Plain for every other notice.
type Kind string

const (
	Plain   Kind = "plain"
	Upgrade Kind = "upgrade"
)

// HolderState is what the core was last told of a role's holder.
type HolderState string

const (
	// HolderNone is no holder and no claim, the zero value.
	HolderNone HolderState = ""
	// Running is a session of the role that runs.
	Running HolderState = "running"
	// Startable is no session, and Legion can start one.
	Startable HolderState = "startable"
	// NotStartable is no session, and Legion cannot start one: its start failed, its role or model
	// is gone, or its claim failed or retired.
	NotStartable HolderState = "not_startable"
	// Suspended is a holder suspended by the controller, an operator or admission, which Legion
	// cannot start until the suspension ends.
	Suspended HolderState = "suspended"
	// NotAdmitted is a holder whose tree waits in the admission line with no slot.
	NotAdmitted HolderState = "not_admitted"
)

// Holder is a holder's state and whether its issue is eligible: in the workflow, neither it nor an
// issue above it in backlog or without its `legion` label, and its project not paused. For the
// controller, eligible is its project not paused. The zero Holder is a role the core was told
// nothing of.
type Holder struct {
	State    HolderState
	Eligible bool
}

// Notice is one notice the core holds: published to its current target and not yet taken there.
type Notice struct {
	ID   string
	To   Target
	Kind Kind
	// Created is when it was raised.
	Created core.Time
	// Attempts counts its publishes; a result names the publish it answers by this count.
	Attempts int64
	// Escalated says it went on to the controller.
	Escalated bool
	// Sent is when the publish to its current target went out; the keep there ends at Sent+Keep.
	Sent core.Time
}

// Target is where x waits now: its recipient, until it went on to the controller.
func (x Notice) Target() Target {
	if x.Escalated {
		return ControllerTarget
	}
	return x.To
}

// RoleHolder is one role's holder as last told.
type RoleHolder struct {
	Role   string
	Holder Holder
}

// State is one project's notice core: the notices it holds in the order they came, each role's
// holder newest first with one entry per role, the controller's holder, and the clock, the latest
// runner time of an event.
type State struct {
	Notices    []Notice
	Holders    []RoleHolder
	Controller Holder
	Now        core.Time
}

// Refusal says why a target's session or Envoy's listener refused a publish.
type Refusal string

const (
	// RefusedMode is a holder that does not take the notice's delivery mode.
	RefusedMode Refusal = "mode"
	// RefusedDenied is a forward the listener's NATS grant denied.
	RefusedDenied Refusal = "denied"
	// RefusedMessage is the listener's refusal of the message itself.
	RefusedMessage Refusal = "message"
)

// OutcomeKind is what Envoy answered one publish.
type OutcomeKind string

const (
	// Reached is a session of the target that took it.
	Reached OutcomeKind = "reached"
	// Held is Envoy keeping it, no session having taken it yet.
	Held OutcomeKind = "held"
	// Refused is a refusal, for Why.
	Refused OutcomeKind = "refused"
	// Failed is a publish that did not reach Envoy, or whose forward failed.
	Failed OutcomeKind = "failed"
)

// Outcome is Envoy's answer to one publish; Why is set for Refused alone.
type Outcome struct {
	Kind OutcomeKind
	Why  Refusal
}

type EventKind string

const (
	EventRaise  EventKind = "raise"
	EventResult EventKind = "result"
	EventHolder EventKind = "holder"
	EventTick   EventKind = "tick"
)

// Event is one input of the core at runner time At; the fields of its Kind carry its payload.
type Event struct {
	Kind EventKind
	At   core.Time
	// ID is the notice of a raise or a result.
	ID string
	// Target is a raise's recipient, or whose holder a holder event tells.
	Target Target
	// NoticeKind is a raise's.
	NoticeKind Kind
	// Attempt is the publish a result answers.
	Attempt int64
	// Outcome is a result's.
	Outcome Outcome
	// Holder is a holder event's.
	Holder Holder
}

// RaiseEvent is a producer's raise of notice id to t, of kind k.
func RaiseEvent(id string, t Target, k Kind, at core.Time) Event {
	return Event{Kind: EventRaise, At: at, ID: id, Target: t, NoticeKind: k}
}

// ResultEvent is Envoy's answer o to publish attempt of notice id.
func ResultEvent(id string, attempt int64, o Outcome, at core.Time) Event {
	return Event{Kind: EventResult, At: at, ID: id, Attempt: attempt, Outcome: o}
}

// HolderEvent tells that t's holder is now h.
func HolderEvent(t Target, h Holder, at core.Time) Event {
	return Event{Kind: EventHolder, At: at, Target: t, Holder: h}
}

// TickEvent is the runner's clock.
func TickEvent(at core.Time) Event { return Event{Kind: EventTick, At: at} }

type EffectKind string

const (
	// Deliver publishes Attempt of ID to Role's topic.
	Deliver EffectKind = "deliver"
	// Start wants a session of Target for ID.
	Start EffectKind = "start"
	// Escalate publishes Attempt of ID to the project's controller.
	Escalate EffectKind = "escalate"
	// Issue writes ID on its issue as a Dispatch message.
	Issue EffectKind = "issue"
	// Alert gives the alert route one alert of ID, or the log line where no alert topic is set.
	Alert EffectKind = "alert"
	// Outage writes ID into the project's outage item.
	Outage EffectKind = "outage"
)

type Effect struct {
	Kind EffectKind
	ID   string
	// Role is a deliver's.
	Role string
	// Attempt is a deliver's or an escalate's.
	Attempt int64
	// Target is a start's.
	Target Target
}

// Limits is the core's one allowance: Envoy's keep, how long a published message waits for a
// session of its target. The runner reads it from Envoy's own window (roleholder.KeptRoleWindow),
// so the core and the listener keep one clock.
type Limits struct{ Keep core.Time }
