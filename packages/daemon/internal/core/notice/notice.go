// Package notice is the notice core. It decides each notice from its recipient, the state of the
// recipient's holder, Envoy's answers and the clock. It delivers the notice to its recipient, a
// role or the project's controller. A take receipt ends delivery. When the recipient cannot
// take the notice, it stays on its issue as a Dispatch message for the issue's architect.
// The core does not send an operator alert or copy the controller.
//
// The core reads no clock, database or network and starts no goroutine. Its runner supplies
// events and performs their effects.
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
	State        HolderState
	Eligible     bool
	LiveEligible bool
}

// Notice is one notice the core holds: published to its recipient and not yet taken there.
type Notice struct {
	ID       string
	To       Target
	Kind     Kind
	Created  core.Time
	Attempts int64
	Sent     core.Time
	Deadline core.Time `json:",omitempty"`
	Awaiting bool
	LiveOnly bool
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

// OutcomeKind is what Envoy answered one publish. No answer says a session took the publish: only
// Envoy's take receipt does (EventTaken).
type OutcomeKind string

const (
	// Stored is Envoy's 200 holder answer: the stream stored the publish on the holder's agent
	// subject, and the holder's receipt is owed. The holder can lose the role before its session
	// acknowledges the frame, so the core holds the notice as at Held.
	Stored OutcomeKind = "stored"
	// Held is Envoy keeping it on the role's kept lane, no session having taken it yet, or an
	// answer that was lost.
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
	// EventExpired is Envoy's dead letter of the copy of ID it kept for Target: Envoy dropped
	// that copy, and no session took it.
	EventExpired EventKind = "expired"
	// EventTaken is Envoy's receipt that a session of Target took the copy of ID it kept.
	EventTaken EventKind = "taken"
	// EventWithdrawUnsent reports the producer's proof that no copy of ID could have been stored.
	EventWithdrawUnsent EventKind = "withdraw-unsent"
)

// Event is one input of the core at runner time At; the fields of its Kind carry its payload.
type Event struct {
	Kind       EventKind
	At         core.Time
	ID         string
	Target     Target
	NoticeKind Kind
	Attempt    int64
	Outcome    Outcome
	Holder     Holder
	LiveOnly   bool
	Deadline   core.Time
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

// ExpiredEvent is Envoy's dead letter of the copy of notice id it kept for t.
func ExpiredEvent(id string, t Target, at core.Time) Event {
	return Event{Kind: EventExpired, At: at, ID: id, Target: t}
}

// TakenEvent is Envoy's receipt that a session of t took the copy of notice id it kept.
func TakenEvent(id string, t Target, at core.Time) Event {
	return Event{Kind: EventTaken, At: at, ID: id, Target: t}
}

// WithdrawUnsentEvent ends a superseded checks-red notice whose producer proved no copy could
// have been stored. It is not a receipt or a transport result.
func WithdrawUnsentEvent(id string, at core.Time) Event {
	return Event{Kind: EventWithdrawUnsent, At: at, ID: id}
}

type EffectKind string

const (
	// Deliver publishes Attempt of ID to Role's topic, asking Envoy to keep it for KeepFor.
	Deliver EffectKind = "deliver"
	// Start wants a session of Target for ID.
	Start EffectKind = "start"
	// Escalate publishes Attempt of ID, a notice addressed to the project's controller, to the
	// controller, asking Envoy to keep it for KeepFor.
	Escalate EffectKind = "escalate"
	// Issue writes ID on its issue as a Dispatch message.
	Issue EffectKind = "issue"
)

type Effect struct {
	Kind    EffectKind
	ID      string
	Role    string
	Attempt int64
	KeepFor core.Time
	Target  Target
}

// Limits is the core's allowances: Keep, Envoy's keep, how long a published message waits for a
// session of its target; Lag, Envoy's longest lag from a kept copy's keep end to its drop and its
// dead letter; and Grain, the unit of the keep Envoy takes (keep_for is whole minutes from one
// minute, bus.ParseKeepFor). The core moves a notice on from its recipient at Envoy's dead letter
// of the recipient's copy, and at its own bound, Keep plus Lag, only where no dead letter comes.
// The runner reads Keep from Envoy's own window (roleholder.KeptRoleWindow), so the core and the
// listener keep one clock, Lag from the age at which Envoy's sweep warns of a copy no walk ended,
// and Grain is one minute.
type Limits struct{ Keep, Lag, Grain core.Time }

func (l Limits) floor(t core.Time) core.Time {
	if l.Grain == 0 {
		return 0
	}
	return t / l.Grain * l.Grain
}

// Bound is the core's bound at t: Keep plus Lag, the same at every recipient.
func (l Limits) Bound(_ Target) core.Time { return l.Keep + l.Lag }

// EndsAt is the first of the recipient's ordinary bound and the producer's deadline.
func (l Limits) EndsAt(n Notice) core.Time {
	end := n.Sent + l.Bound(n.To)
	if n.Deadline != 0 {
		end = min(end, n.Deadline)
	}
	return end
}
