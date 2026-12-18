package notice_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/notice"
)

// The table copies the events and the expected effects of the decide-checked examples of
// Cores/Notice/Cases.lean and Cores/Notice/ExpiryRows.lean and of each planted fault's control under
// Cores/Notice/Faults: role "1" is the recipient, up a running and eligible holder, ctlUp the
// controller up, the keep 10 ms and Envoy's expiry lag 5 ms, so the bound at each target is 15 ms.

// defaultLimits are the model's table limits (Cases.l): a keep of 10, a lag of 5 and a grain of 1,
// where flooring to the grain changes nothing.
var defaultLimits = notice.Limits{Keep: 10, Lag: 5, Grain: 1}

// deployedLimits are the model's Limits.default: Envoy's one-hour keep, the one-hour lag and
// Envoy's one-minute grain.
var deployedLimits = notice.Limits{Keep: 3_600_000, Lag: 3_600_000, Grain: 60_000}

// grainLimits are G1SubGrainKeep's lg: a keep of 10, five grains of 2, and a lag of 5.
var grainLimits = notice.Limits{Keep: 10, Lag: 5, Grain: 2}

var (
	r1        = notice.RoleTarget("1")
	ctl       = notice.ControllerTarget
	up        = notice.Holder{State: notice.Running, Eligible: true}
	startable = notice.Holder{State: notice.Startable, Eligible: true}
	ctlUp     = notice.HolderEvent(ctl, up, 0)
)

func held(st notice.HolderState) notice.Holder { return notice.Holder{State: st, Eligible: true} }
func role1(h notice.Holder) notice.Event       { return notice.HolderEvent(r1, h, 0) }

func raise(id string, t notice.Target, k notice.Kind, at core.Time) notice.Event {
	return notice.RaiseEvent(id, t, k, at)
}

func result(id string, attempt int64, o notice.Outcome, at core.Time) notice.Event {
	return notice.ResultEvent(id, attempt, o, at)
}

func tick(at core.Time) notice.Event { return notice.TickEvent(at) }

func expired(id string, t notice.Target, at core.Time) notice.Event {
	return notice.ExpiredEvent(id, t, at)
}

func taken(id string, t notice.Target, at core.Time) notice.Event {
	return notice.TakenEvent(id, t, at)
}

func refused(why notice.Refusal) notice.Outcome {
	return notice.Outcome{Kind: notice.Refused, Why: why}
}

var (
	// stored is Envoy's 200 holder answer: the stream stored the publish on the holder's agent
	// subject, and the holder's receipt is owed (the model's Outcome.stored, codec tag 0).
	stored = notice.Outcome{Kind: notice.Stored}
	kept   = notice.Outcome{Kind: notice.Held}
	failed = notice.Outcome{Kind: notice.Failed}
)

// deliver is a first publish of id to role at its attempt, which asks Envoy for the whole keep
// (defaultLimits.Keep): the model's `deliver id role attempt 10`. A republish, and a row under other
// limits, names the keep it asks for (deliverLeft).
func deliver(id, role string, attempt int64) notice.Effect {
	return deliverLeft(id, role, attempt, defaultLimits.Keep)
}

// deliverLeft is a publish of id to role at its attempt that asks Envoy to keep it for keepFor, the
// keep left at the role (the model's keepLeft).
func deliverLeft(id, role string, attempt int64, keepFor core.Time) notice.Effect {
	return notice.Effect{Kind: notice.Deliver, ID: id, Role: role, Attempt: attempt, KeepFor: keepFor}
}

func start(id string, t notice.Target) notice.Effect {
	return notice.Effect{Kind: notice.Start, ID: id, Target: t}
}

// escalate is a first publish of id to the controller, which asks for the whole keep, as deliver
// does at a role.
func escalate(id string, attempt int64) notice.Effect {
	return escalateLeft(id, attempt, defaultLimits.Keep)
}

// escalateLeft is a publish of id to the controller that asks for keepFor, the keep left there.
func escalateLeft(id string, attempt int64, keepFor core.Time) notice.Effect {
	return notice.Effect{Kind: notice.Escalate, ID: id, Attempt: attempt, KeepFor: keepFor}
}

func issue(id string) notice.Effect  { return notice.Effect{Kind: notice.Issue, ID: id} }
func alert(id string) notice.Effect  { return notice.Effect{Kind: notice.Alert, ID: id} }
func outage(id string) notice.Effect { return notice.Effect{Kind: notice.Outage, ID: id} }

func effects(es ...notice.Effect) []notice.Effect { return es }

type row struct {
	name string
	// limits is the row's limits: defaultLimits where it is the zero Limits.
	limits notice.Limits
	events []notice.Event
	// want holds the effects of events[i] for each index the Lean checks; nil compares with Step's
	// nil.
	want map[int][]notice.Effect
	// held is the ids held after the last event, where checkHeld.
	held      []string
	checkHeld bool
}

// limitsOf is the limits r runs under.
func (r row) limitsOf() notice.Limits {
	if r.limits == (notice.Limits{}) {
		return defaultLimits
	}
	return r.limits
}

// run applies r's events from the empty state and answers each event's effects and the last state.
func (r row) run() ([][]notice.Effect, notice.State) {
	l := r.limitsOf()
	var s notice.State
	var each [][]notice.Effect
	for _, e := range r.events {
		var effs []notice.Effect
		s, effs = notice.Step(l, s, e)
		each = append(each, effs)
	}
	return each, s
}

func ids(s notice.State) []string {
	var out []string
	for _, x := range s.Notices {
		out = append(out, x.ID)
	}
	return out
}

// The plant rows: each planted fault's witness under the model, as its control states it.
var plantRows = []row{
	{name: "F1 a notice to a suspended owner goes to the controller at once",
		events: []notice.Event{ctlUp, role1(held(notice.Suspended)), raise("1", r1, notice.Plain, 1)},
		want:   map[int][]notice.Effect{2: effects(escalate("1", 1))}},
	{name: "F2 a later notice to the same recipient is not fenced",
		events: []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0), result("1", 1, kept, 1), raise("2", r1, notice.Plain, 1),
			result("2", 1, kept, 2), tick(15), result("1", 2, kept, 16), result("2", 1, kept, 17)},
		want: map[int][]notice.Effect{4: effects(deliver("2", "1", 1)), 6: effects(escalate("1", 2)), 7: effects(escalate("2", 2))}},
	{name: "F3 a notice to a startable owner goes to the controller at the bound",
		events: []notice.Event{ctlUp, role1(startable), raise("1", r1, notice.Plain, 0), result("1", 1, kept, 1), tick(16)},
		want:   map[int][]notice.Effect{2: effects(deliver("1", "1", 1), start("1", r1)), 4: effects(escalate("1", 2))}},
	{name: "F4 a notice to an owner that will not start goes to the controller",
		events: []notice.Event{ctlUp, role1(held(notice.NotStartable)), raise("1", r1, notice.Plain, 1)},
		want:   map[int][]notice.Effect{2: effects(escalate("1", 1))}},
	{name: "F5 an owner whose tree lingers sends an answered notice to the controller",
		events: []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0), result("1", 1, kept, 1),
			notice.HolderEvent(r1, notice.Holder{State: notice.Running}, 2)},
		want: map[int][]notice.Effect{4: effects(escalate("1", 2))}},
	{name: "F6 a notice to a role the core was told nothing of goes to the controller",
		events: []notice.Event{ctlUp, raise("1", notice.RoleTarget("7"), notice.Plain, 1)},
		want:   map[int][]notice.Effect{1: effects(escalate("1", 1))}},
	{name: "F7 a holder that refuses the delivery mode sends the notice to the controller",
		events: []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0), result("1", 1, refused(notice.RefusedMode), 1)},
		want:   map[int][]notice.Effect{3: effects(escalate("1", 2))}},
	{name: "F8 a denied forward sends the notice to the controller",
		events: []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0), result("1", 1, refused(notice.RefusedDenied), 1)},
		want:   map[int][]notice.Effect{3: effects(escalate("1", 2))}},
	{name: "F9 a refused message goes to the controller",
		events: []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0), result("1", 1, refused(notice.RefusedMessage), 1)},
		want:   map[int][]notice.Effect{3: effects(escalate("1", 2))}},
	{name: "F10 a failed publish goes again with no copy limit",
		events: []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0), result("1", 1, failed, 1), result("1", 2, failed, 2),
			result("1", 3, failed, 3), result("1", 4, failed, 4)},
		want: map[int][]notice.Effect{6: effects(deliverLeft("1", "1", 5, 6))}},
	{name: "F11 a publish Envoy keeps stays held",
		events:    []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0), result("1", 1, kept, 1)},
		want:      map[int][]notice.Effect{3: nil},
		held:      []string{"1"},
		checkHeld: true},
	{name: "F12 the owner notice of a suspended owner goes to the controller in its own step",
		events: []notice.Event{ctlUp, role1(held(notice.Suspended)), raise("1", r1, notice.Plain, 1)},
		want:   map[int][]notice.Effect{2: effects(escalate("1", 1))}},
	{name: "C1 a notice to no controller goes into the outage item at once",
		events: []notice.Event{raise("1", ctl, notice.Plain, 1)},
		want:   map[int][]notice.Effect{0: effects(outage("1"))}},
	{name: "C2 a notice the controller does not take by its bound goes into the outage item",
		events: []notice.Event{notice.HolderEvent(ctl, startable, 0), raise("1", ctl, notice.Plain, 0), result("1", 1, kept, 1), tick(16)},
		want:   map[int][]notice.Effect{1: effects(escalate("1", 1), start("1", ctl)), 2: nil, 3: effects(outage("1"))}},
	{name: "C3 a notice with no controller registered is written into the outage item",
		events: []notice.Event{raise("1", ctl, notice.Plain, 1)},
		want:   map[int][]notice.Effect{0: effects(outage("1"))}},
	{name: "R1 a role message to a released role is delivered and its role started",
		events: []notice.Event{ctlUp, role1(startable), raise("1", r1, notice.Plain, 1)},
		want:   map[int][]notice.Effect{2: effects(deliver("1", "1", 1), start("1", r1))}},
	{name: "R2 a message no session took by its bound goes to the controller",
		events: []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0), result("1", 1, kept, 1), tick(15)},
		want:   map[int][]notice.Effect{4: effects(escalate("1", 2))}},
	{name: "R3 a conflict notice to a role nobody holds goes to the controller at once",
		events: []notice.Event{ctlUp, role1(held(notice.HolderNone)), raise("1", r1, notice.Plain, 1)},
		want:   map[int][]notice.Effect{2: effects(escalate("1", 1))}},
	{name: "R3 a conflict notice to a failed claim goes to the controller",
		events: []notice.Event{ctlUp, role1(held(notice.NotStartable)), raise("1", r1, notice.Plain, 1)},
		want:   map[int][]notice.Effect{2: effects(escalate("1", 1))}},
	{name: "U1 an upgrade notice its owner cannot take is written on the issue with one alert",
		events: []notice.Event{ctlUp, role1(held(notice.NotStartable)), raise("1", r1, notice.Upgrade, 1)},
		want:   map[int][]notice.Effect{2: effects(issue("1"), alert("1"))}},
	{name: "a notice waits at its running recipient until the bound, not until the table's controller point",
		limits: deployedLimits,
		events: []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0), tick(1_880_000)},
		want:   map[int][]notice.Effect{3: nil}},
	{name: "A1 a notice whose publish has no answer stays put at the bound",
		events:    []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0), tick(15)},
		want:      map[int][]notice.Effect{3: nil},
		held:      []string{"1"},
		checkHeld: true},
	{name: "E1 the keep's end alone moves nothing, and Envoy's receipt later ends it",
		events:    []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0), result("1", 1, kept, 1), tick(10), taken("1", r1, 12)},
		want:      map[int][]notice.Effect{4: nil, 5: nil},
		checkHeld: true},
	{name: "E2 a millisecond before the bound moves nothing",
		events:    []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0), result("1", 1, kept, 1), tick(14), taken("1", r1, 14)},
		want:      map[int][]notice.Effect{4: nil, 5: nil},
		checkHeld: true},
	{name: "H1 a publish answered 200 holder whose takeover copy dead-letters goes to the controller",
		events: []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0), result("1", 1, stored, 1), expired("1", r1, 12), tick(16)},
		want:   map[int][]notice.Effect{3: nil, 4: effects(escalate("1", 2)), 5: nil}},
	{name: "E3 a second dead letter of the recipient's copy changes nothing",
		events: []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0), result("1", 1, kept, 1), expired("1", r1, 12),
			expired("1", r1, 13)},
		want: map[int][]notice.Effect{4: effects(escalate("1", 2)), 5: nil}, held: []string{"1"}, checkHeld: true},
	{name: "E3 a dead letter of the recipient's copy after the bound changes nothing",
		events: []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0), result("1", 1, kept, 1), tick(15), expired("1", r1, 18)},
		want:   map[int][]notice.Effect{4: effects(escalate("1", 2)), 5: nil}, held: []string{"1"}, checkHeld: true},
	{name: "E4 the controller's keep end alone moves nothing, and its take receipt ends the notice",
		events: []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0), result("1", 1, kept, 1), expired("1", r1, 12),
			result("1", 2, kept, 13), tick(22), taken("1", ctl, 24)},
		want: map[int][]notice.Effect{4: effects(escalate("1", 2)), 6: nil, 7: nil}, checkHeld: true},
	{name: "T1 a take receipt ends the notice before the bound",
		events:    []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0), result("1", 1, kept, 1), taken("1", r1, 5), tick(15)},
		want:      map[int][]notice.Effect{4: nil, 5: nil},
		checkHeld: true},
	{name: "G1 under a grain of 2 a failure with under one grain left publishes nothing",
		limits: grainLimits,
		events: []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0), result("1", 1, failed, 9)},
		want:   map[int][]notice.Effect{3: nil}, held: []string{"1"}, checkHeld: true},
	{name: "G1 under a grain of 2 a republish asks for the keep left floored to the grain",
		limits: grainLimits,
		events: []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0), result("1", 1, failed, 3)},
		want:   map[int][]notice.Effect{3: effects(deliverLeft("1", "1", 2, 6))}},
}

func lastOnly(events []notice.Event, want []notice.Effect) map[int][]notice.Effect {
	return map[int][]notice.Effect{len(events) - 1: want}
}

func caseRow(name string, events []notice.Event, want []notice.Effect) row {
	return row{name: name, events: events, want: lastOnly(events, want)}
}

func caseRowHeld(name string, events []notice.Event, want []notice.Effect, held []string) row {
	return row{name: name, events: events, want: lastOnly(events, want), held: held, checkHeld: true}
}

func then(es []notice.Event, more ...notice.Event) []notice.Event {
	return append(slices.Clone(es), more...)
}

var delivered = []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0)}

// answered is delivered with Envoy's answer held to its publish, at 1.
var answered = then(delivered, result("1", 1, kept, 1))

// The rows of Cores/Notice/Cases.lean: the model's behaviour by holder, bound, answer and holder
// change.
var caseRows = []row{
	caseRow("a running recipient takes the delivery", delivered, effects(deliver("1", "1", 1))),
	caseRow("a startable recipient takes the delivery and a start",
		[]notice.Event{ctlUp, role1(startable), raise("1", r1, notice.Plain, 0)}, effects(deliver("1", "1", 1), start("1", r1))),
	caseRow("a suspended recipient sends it to the controller",
		[]notice.Event{ctlUp, role1(held(notice.Suspended)), raise("1", r1, notice.Plain, 0)}, effects(escalate("1", 1))),
	caseRow("a recipient not admitted sends it to the controller",
		[]notice.Event{ctlUp, role1(held(notice.NotAdmitted)), raise("1", r1, notice.Plain, 0)}, effects(escalate("1", 1))),
	caseRow("a recipient that cannot start sends it to the controller",
		[]notice.Event{ctlUp, role1(held(notice.NotStartable)), raise("1", r1, notice.Plain, 0)}, effects(escalate("1", 1))),
	caseRow("a recipient with no holder sends it to the controller",
		[]notice.Event{ctlUp, role1(held(notice.HolderNone)), raise("1", r1, notice.Plain, 0)}, effects(escalate("1", 1))),
	caseRow("a recipient never told of sends it to the controller",
		[]notice.Event{ctlUp, raise("1", r1, notice.Plain, 0)}, effects(escalate("1", 1))),
	caseRow("a running recipient that is not eligible sends it to the controller",
		[]notice.Event{ctlUp, role1(notice.Holder{State: notice.Running}), raise("1", r1, notice.Plain, 0)}, effects(escalate("1", 1))),
	caseRowHeld("nobody takes it, so it goes into the outage item",
		[]notice.Event{role1(held(notice.Suspended)), raise("1", r1, notice.Plain, 0)}, effects(outage("1")), nil),
	caseRow("a notice to a running controller is published to it",
		[]notice.Event{ctlUp, raise("1", ctl, notice.Plain, 0)}, effects(escalate("1", 1))),
	caseRow("a notice to a startable controller is published and the controller started",
		[]notice.Event{notice.HolderEvent(ctl, startable, 0), raise("1", ctl, notice.Plain, 0)}, effects(escalate("1", 1), start("1", ctl))),
	caseRow("a notice to no controller goes into the outage item",
		[]notice.Event{raise("1", ctl, notice.Plain, 0)}, effects(outage("1"))),
	caseRow("an upgrade notice its recipient cannot take is written on the issue",
		[]notice.Event{ctlUp, role1(held(notice.NotStartable)), raise("1", r1, notice.Upgrade, 0)}, effects(issue("1"), alert("1"))),
	caseRow("an upgrade notice to the controller is written on the issue",
		[]notice.Event{ctlUp, raise("1", ctl, notice.Upgrade, 0)}, effects(issue("1"), alert("1"))),
	caseRow("an upgrade notice its recipient takes is delivered",
		[]notice.Event{ctlUp, role1(up), raise("1", r1, notice.Upgrade, 0)}, effects(deliver("1", "1", 1))),
	caseRow("a raise of a held id changes nothing", then(delivered, raise("1", r1, notice.Plain, 1)), nil),
	caseRow("before the recipient's bound nothing moves", then(answered, tick(14)), nil),
	caseRow("at the recipient's bound it goes to the controller", then(answered, tick(15)), effects(escalate("1", 2))),
	caseRow("before the controller's bound nothing moves", then(answered, tick(15), result("1", 2, kept, 16), tick(29)), nil),
	caseRow("at the controller's bound it goes into the outage item",
		then(answered, tick(15), result("1", 2, kept, 16), tick(30)), effects(outage("1"))),
	caseRow("at its recipient's bound an upgrade notice is written on the issue",
		[]notice.Event{ctlUp, role1(up), raise("1", r1, notice.Upgrade, 0), result("1", 1, kept, 1), tick(15)}, effects(issue("1"), alert("1"))),
	caseRowHeld("a notice whose publish has no answer stays put at the bound", then(delivered, tick(15)), nil, []string{"1"}),
	caseRow("the answer that comes after the bound moves it on", then(delivered, tick(15), result("1", 1, kept, 16)), effects(escalate("1", 2))),
	caseRowHeld("a notice whose publish has no answer stays put when its recipient stops taking it",
		then(delivered, notice.HolderEvent(r1, notice.Holder{State: notice.Running}, 1)), nil, []string{"1"}),
	caseRow("the answer that comes after its recipient stopped taking it moves it on",
		then(delivered, notice.HolderEvent(r1, notice.Holder{State: notice.Running}, 1), result("1", 1, kept, 2)), effects(escalate("1", 2))),
	caseRow("a later notice to the same recipient is delivered at once", then(delivered, raise("2", r1, notice.Plain, 1)),
		effects(deliver("2", "1", 1))),
	caseRow("a later notice to the same recipient has its own bound",
		then(delivered, raise("2", r1, notice.Plain, 1), result("1", 1, kept, 1), result("2", 1, kept, 2), tick(15), tick(16)),
		effects(escalate("2", 2))),
	{name: "a keep and a lag of 0: the publish waits for its answer", limits: notice.Limits{Grain: 1},
		events: delivered, want: lastOnly(delivered, effects(deliverLeft("1", "1", 1, 0)))},
	{name: "a keep and a lag of 0: the answer moves it to the controller", limits: notice.Limits{Grain: 1},
		events: then(delivered, result("1", 1, kept, 0)), want: lastOnly(then(delivered, result("1", 1, kept, 0)), effects(escalateLeft("1", 2, 0)))},
	{name: "a keep and a lag of 0: the controller's answer moves it into the outage item", limits: notice.Limits{Grain: 1},
		events: then(delivered, result("1", 1, kept, 0), result("1", 2, kept, 0)),
		want:   lastOnly(then(delivered, result("1", 1, kept, 0), result("1", 2, kept, 0)), effects(outage("1")))},
	caseRowHeld("a publish answered 200 holder waits for its receipt", then(delivered, result("1", 1, stored, 1)), nil, []string{"1"}),
	caseRowHeld("the receipt ends it", then(delivered, result("1", 1, stored, 1), taken("1", r1, 2)), nil, nil),
	caseRowHeld("Envoy keeps it, so it waits", then(delivered, result("1", 1, kept, 1)), nil, []string{"1"}),
	caseRow("a refusal of the mode sends it to the controller",
		then(delivered, result("1", 1, refused(notice.RefusedMode), 1)), effects(escalate("1", 2))),
	caseRow("a denied forward sends it to the controller",
		then(delivered, result("1", 1, refused(notice.RefusedDenied), 1)), effects(escalate("1", 2))),
	caseRow("a refused message sends it to the controller",
		then(delivered, result("1", 1, refused(notice.RefusedMessage), 1)), effects(escalate("1", 2))),
	caseRow("a refusal at the controller sends it into the outage item",
		[]notice.Event{ctlUp, raise("1", ctl, notice.Plain, 0), result("1", 1, refused(notice.RefusedMessage), 1)}, effects(outage("1"))),
	caseRow("a failed publish at the bound moves it on instead of going again",
		then(delivered, result("1", 1, failed, 1), result("1", 2, failed, 2), result("1", 3, failed, 15)), effects(escalate("1", 4))),
	caseRowHeld("an answer to an earlier publish changes nothing",
		then(delivered, result("1", 1, failed, 1), result("1", 1, stored, 2)), nil, []string{"1"}),
	caseRow("a recipient made startable is started", then(answered, notice.HolderEvent(r1, startable, 2)), effects(start("1", r1))),
	caseRow("a recipient suspended sends it to the controller",
		then(answered, notice.HolderEvent(r1, held(notice.Suspended), 2)), effects(escalate("1", 2))),
	caseRow("a recipient made ineligible sends it to the controller",
		then(answered, notice.HolderEvent(r1, notice.Holder{State: notice.Running}, 2)), effects(escalate("1", 2))),
	caseRow("a recipient whose start fails while it waits sends it to the controller",
		then(answered, notice.HolderEvent(r1, held(notice.NotStartable), 2)), effects(escalate("1", 2))),
	caseRow("a controller that stops sends it into the outage item",
		[]notice.Event{ctlUp, raise("1", ctl, notice.Plain, 0), result("1", 1, kept, 1), notice.HolderEvent(ctl, held(notice.HolderNone), 2)},
		effects(outage("1"))),
}

// keptAt1 is notice 1 raised to role 1, whose session runs, and kept by Envoy at 1; atHolder the
// same notice stored by the stream on the holder's agent subject at 1 (200 holder), its receipt
// owed; atController the notice kept at 1 and sent to the controller on role 1's dead letter at 12,
// and kept there by Envoy at 13.
var (
	keptAt1      = answered
	atHolder     = then(delivered, result("1", 1, stored, 1))
	atController = then(answered, expired("1", r1, 12), result("1", 2, kept, 13))
)

// The rows of Cores/Notice/ExpiryRows.lean: Envoy's dead letter of a target's kept copy and its
// receipt that a session took one, each row naming its theorem.
var expiryRows = []row{
	// dead_letter_in_time
	caseRowHeld("the recipient's dead letter before the bound sends it to the controller",
		then(keptAt1, expired("1", r1, 12)), effects(escalate("1", 2)), []string{"1"}),
	caseRowHeld("the bound after the recipient's dead letter changes nothing",
		then(keptAt1, expired("1", r1, 12), tick(15)), nil, []string{"1"}),
	// dead_letter_by_existing_rules
	caseRowHeld("a dead letter writes an upgrade notice on its issue with one alert",
		[]notice.Event{ctlUp, role1(up), raise("1", r1, notice.Upgrade, 0), result("1", 1, kept, 1), expired("1", r1, 12)},
		effects(issue("1"), alert("1")), nil),
	caseRowHeld("a dead letter with no controller writes the notice into the outage item",
		[]notice.Event{role1(up), raise("1", r1, notice.Plain, 0), result("1", 1, kept, 1), expired("1", r1, 12)},
		effects(outage("1")), nil),
	// envoy_down_bound
	caseRow("with no dead letter the keep's end moves nothing", then(keptAt1, tick(10)), nil),
	caseRowHeld("with no dead letter nothing moves before the bound", then(keptAt1, tick(14)), nil, []string{"1"}),
	caseRowHeld("with no dead letter the bound sends it to the controller", then(keptAt1, tick(15)), effects(escalate("1", 2)), []string{"1"}),
	// late_dead_letter_no_change
	caseRowHeld("a dead letter of the recipient's copy after the bound's move changes nothing",
		then(keptAt1, tick(15), expired("1", r1, 18)), nil, []string{"1"}),
	caseRowHeld("a second dead letter changes nothing", then(keptAt1, expired("1", r1, 12), expired("1", r1, 13)), nil, []string{"1"}),
	// taken_before_expiry
	caseRowHeld("Envoy's receipt that a later holder took the copy ends it", then(keptAt1, taken("1", r1, 5)), nil, nil),
	caseRowHeld("after Envoy's take receipt the bound changes nothing", then(keptAt1, taken("1", r1, 5), tick(15)), nil, nil),
	// holder_receipt_ends
	caseRowHeld("a publish answered 200 holder waits at its recipient", then(atHolder), nil, []string{"1"}),
	caseRowHeld("a publish answered 200 holder moves nothing before the bound", then(atHolder, tick(14)), nil, []string{"1"}),
	caseRowHeld("the holder's receipt ends it", then(atHolder, taken("1", r1, 5)), nil, nil),
	caseRowHeld("after the holder's receipt the bound writes nothing", then(atHolder, taken("1", r1, 5), tick(15)), nil, nil),
	// holder_dead_letter_escalates
	caseRowHeld("the dead letter of a 200 holder publish's takeover copy sends it to the controller",
		then(atHolder, expired("1", r1, 12)), effects(escalate("1", 2)), []string{"1"}),
	caseRow("the bound after that dead letter changes nothing", then(atHolder, expired("1", r1, 12), tick(15)), nil),
	caseRowHeld("with no dead letter the bound sends a 200 holder publish to the controller",
		then(atHolder, tick(15)), effects(escalate("1", 2)), []string{"1"}),
	// controller_dead_letter
	caseRowHeld("the controller's dead letter writes it into the outage item", then(atController, expired("1", ctl, 25)),
		effects(outage("1")), nil),
	caseRow("at the controller the keep's end moves nothing", then(atController, tick(22)), nil),
	caseRow("at the controller nothing moves before the bound", then(atController, tick(26)), nil),
	caseRowHeld("at the controller the bound writes it into the outage item", then(atController, tick(27)), effects(outage("1")), nil),
	caseRowHeld("at the controller a dead letter of the recipient's copy changes nothing", then(atController, expired("1", r1, 20)),
		nil, []string{"1"}),
	// taken_at_controller
	caseRowHeld("Envoy's receipt that a controller session took the copy ends it", then(atController, taken("1", ctl, 20)), nil, nil),
	caseRowHeld("after the controller's take receipt its bound writes nothing", then(atController, taken("1", ctl, 20), tick(27)), nil, nil),
	// dead_letter_while_awaiting
	caseRowHeld("a dead letter while the publish has no answer changes nothing",
		then(delivered, expired("1", r1, 12)), nil, []string{"1"}),
	caseRowHeld("the answer after that dead letter waits for the bound",
		then(delivered, expired("1", r1, 12), result("1", 1, kept, 13)), nil, []string{"1"}),
	caseRow("the bound after that answer sends it to the controller",
		then(delivered, expired("1", r1, 12), result("1", 1, kept, 13), tick(15)), effects(escalate("1", 2))),
	// republish_keeps_time_left
	caseRow("a republish asks Envoy for the keep left: 9 after a failure at 1",
		then(delivered, result("1", 1, failed, 1)), effects(deliverLeft("1", "1", 2, 9))),
	caseRow("a republish asks Envoy for the keep left: 6 after a failure at 4",
		then(delivered, result("1", 1, failed, 1), result("1", 2, failed, 4)), effects(deliverLeft("1", "1", 3, 6))),
	caseRow("a republish asks Envoy for the keep left: 1 after a failure at 9",
		then(delivered, result("1", 1, failed, 1), result("1", 2, failed, 4), result("1", 3, failed, 9)),
		effects(deliverLeft("1", "1", 4, 1))),
	// no_publish_without_keep_left
	caseRowHeld("a failure with no keep left publishes nothing and waits at the recipient",
		then(delivered, result("1", 1, failed, 10)), nil, []string{"1"}),
	caseRowHeld("with no keep left nothing moves before the bound", then(delivered, result("1", 1, failed, 10), tick(14)), nil, []string{"1"}),
	caseRowHeld("with no keep left the bound sends it to the controller",
		then(delivered, result("1", 1, failed, 10), tick(15)), effects(escalate("1", 2)), []string{"1"}),
	caseRowHeld("with no keep left a dead letter sends it to the controller",
		then(delivered, result("1", 1, failed, 10), expired("1", r1, 12)), effects(escalate("1", 2)), []string{"1"}),
	// controller_republish_keeps_time_left
	caseRowHeld("at the recipient's bound it goes to the controller asking for the whole keep",
		then(keptAt1, tick(15)), effects(escalate("1", 2)), []string{"1"}),
	caseRowHeld("a republish to the controller asks for the keep left there: 7 after a failure at 18",
		then(keptAt1, tick(15), result("1", 2, failed, 18)), effects(escalateLeft("1", 3, 7)), []string{"1"}),
	caseRowHeld("a controller failure with no keep left publishes nothing and waits there",
		then(keptAt1, tick(15), result("1", 2, failed, 25)), nil, []string{"1"}),
	caseRowHeld("with no keep left at the controller nothing moves before its bound",
		then(keptAt1, tick(15), result("1", 2, failed, 25), tick(29)), nil, []string{"1"}),
	caseRowHeld("with no keep left at the controller its bound writes the outage",
		then(keptAt1, tick(15), result("1", 2, failed, 25), tick(30)), effects(outage("1")), nil),
	// grain_boundary, at the deployed limits: a republish asks for the keep left floored to the
	// minute; exactly one minute left asks for one minute; a millisecond less publishes nothing,
	// and the notice waits for its dead letter or its bound.
	grainRow("the first publish asks for the whole hour", nil, effects(deliverLeft("1", "1", 1, 3_600_000))),
	grainRow("a failure at 1 s asks for 59 min, the 59 min 59 s left floored to the minute",
		[]notice.Event{result("1", 1, failed, 1_000)}, effects(deliverLeft("1", "1", 2, 3_540_000))),
	grainRow("a failure with exactly one minute left asks for one minute",
		[]notice.Event{result("1", 1, failed, 3_540_000)}, effects(deliverLeft("1", "1", 2, 60_000))),
	grainRow("a failure with a millisecond under one minute left publishes nothing",
		[]notice.Event{result("1", 1, failed, 3_540_001)}, nil),
	grainRow("under one minute left, the dead letter sends it to the controller asking for the hour",
		[]notice.Event{result("1", 1, failed, 3_540_001), expired("1", r1, 3_660_000)}, effects(escalateLeft("1", 2, 3_600_000))),
	grainRow("under one minute left, nothing moves a millisecond before the bound",
		[]notice.Event{result("1", 1, failed, 3_540_001), tick(7_199_999)}, nil),
	grainRow("under one minute left, the bound sends it to the controller asking for the hour",
		[]notice.Event{result("1", 1, failed, 3_540_001), tick(7_200_000)}, effects(escalateLeft("1", 2, 3_600_000))),
}

// grainRow is a grain_boundary row: under the deployed limits, a raise of notice 1 to running,
// eligible role 1 at 0, then after, whose last event's effects are want.
func grainRow(name string, after []notice.Event, want []notice.Effect) row {
	events := slices.Concat([]notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0)}, after)
	return row{name: "grain_boundary " + name, limits: deployedLimits, events: events, want: lastOnly(events, want)}
}

// The conflict notice (a phase owner told that its pull request conflicts with its base) under each
// answer the delivery replay of the stall-notice model put to the outbox, as the theorems of
// Cores/Notice/ConflictRows.lean state them, each row naming its theorem: the owner's live session;
// a live claim whose topic no session holds, which is a running holder whose notice Envoy keeps, so
// the controller gets it only at the bound; a role with no claim, at the raise or while the notice
// waits, its publish answered; a released claim, which is the replay's pause that has ended too; a
// project's active pause, whose owner is not eligible, with its controller running or paused too,
// and told controller first as the runner tells it; a receipt that did not come in time and a
// forward that failed; a holder that refuses the delivery mode; and a forward the listener's grant
// denies. Whether the conflict is still owed is asked before the raise, since the core withdraws no
// notice.
var (
	conflict       = raise("conflict", r1, notice.Plain, 0)
	paused         = notice.Holder{State: notice.Running}
	sent           = []notice.Event{ctlUp, role1(up), conflict}
	conflictKept   = then(sent, result("conflict", 1, kept, 1))
	ctlPaused      = notice.HolderEvent(ctl, paused, 2)
	ownerPaused    = notice.HolderEvent(r1, paused, 2)
	conflictPaused = then(conflictKept, ownerPaused, ctlPaused)
)

var conflictReplayRows = []row{
	// live_reached
	{name: "the owner's live session takes the conflict notice, which Envoy's receipt tells",
		events: then(sent, result("conflict", 1, stored, 1), taken("conflict", r1, 2)),
		want:   map[int][]notice.Effect{2: effects(deliver("conflict", "1", 1)), 3: nil, 4: nil}, checkHeld: true},
	{name: "the conflict notice its owner's 200 holder answered waits for its receipt",
		events: then(sent, result("conflict", 1, stored, 1)),
		want:   map[int][]notice.Effect{3: nil}, held: []string{"conflict"}, checkHeld: true},
	// no_subscriber_kept_then_controller
	{name: "a conflict notice to a live claim with no subscriber is kept, then goes to the controller at the bound",
		events: then(conflictKept, tick(14), tick(15)),
		want:   map[int][]notice.Effect{2: effects(deliver("conflict", "1", 1)), 3: nil, 4: nil, 5: effects(escalate("conflict", 2))},
		held:   []string{"conflict"}, checkHeld: true},
	// no_claim_to_controller
	caseRowHeld("a conflict notice to an owner with no claim goes to the controller at once",
		[]notice.Event{ctlUp, role1(held(notice.HolderNone)), conflict}, effects(escalate("conflict", 1)), []string{"conflict"}),
	caseRowHeld("a conflict notice to an owner with no claim in a paused project goes to the controller at once",
		[]notice.Event{ctlUp, role1(notice.Holder{}), conflict}, effects(escalate("conflict", 1)), []string{"conflict"}),
	caseRowHeld("a conflict notice whose owner's claim goes while it waits goes to the controller",
		then(conflictKept, notice.HolderEvent(r1, held(notice.HolderNone), 2)), effects(escalate("conflict", 2)), []string{"conflict"}),
	caseRowHeld("a conflict notice whose owner's claim goes while it waits in a paused project goes to the controller",
		then(conflictKept, notice.HolderEvent(r1, notice.Holder{}, 2)), effects(escalate("conflict", 2)), []string{"conflict"}),
	// released_delivers_and_starts
	caseRow("a conflict notice to a released owner is delivered and the owner started",
		[]notice.Event{ctlUp, role1(startable), conflict}, effects(deliver("conflict", "1", 1), start("conflict", r1))),
	caseRowHeld("a conflict notice whose owner is released while it waits gets a start",
		then(sent, notice.HolderEvent(r1, startable, 1)), effects(start("conflict", r1)), []string{"conflict"}),
	// paused_to_controller
	caseRowHeld("a conflict notice to a paused owner whose controller runs goes to the controller",
		[]notice.Event{ctlUp, role1(paused), conflict}, effects(escalate("conflict", 1)), []string{"conflict"}),
	caseRowHeld("a conflict notice whose owner is paused while it waits goes to the controller",
		then(conflictKept, ownerPaused), effects(escalate("conflict", 2)), []string{"conflict"}),
	// paused_with_controller_to_outage
	caseRowHeld("a conflict notice to a live paused owner, its controller paused too, goes into the outage item",
		[]notice.Event{notice.HolderEvent(ctl, paused, 0), role1(paused), conflict}, effects(outage("conflict")), nil),
	caseRowHeld("a conflict notice to a paused owner with no session, its controller paused too, goes into the outage item",
		[]notice.Event{notice.HolderEvent(ctl, paused, 0), role1(notice.Holder{State: notice.Startable}), conflict},
		effects(outage("conflict")), nil),
	// paused_controller_first_never_published
	{name: "a pause told controller first while the conflict notice waits never publishes to the controller",
		events: then(conflictKept, ctlPaused, ownerPaused),
		want:   map[int][]notice.Effect{4: nil, 5: effects(outage("conflict"))}, checkHeld: true},
	// paused_owner_first_publishes
	{name: "a pause told owner first publishes to the paused controller, then its answer the outage item",
		events: then(conflictPaused, result("conflict", 2, kept, 2)),
		want:   map[int][]notice.Effect{4: effects(escalate("conflict", 2)), 5: nil, 6: effects(outage("conflict"))}, checkHeld: true},
	// not_delivered_publishes_again
	caseRowHeld("a conflict notice whose receipt did not come in time goes again",
		then(sent, result("conflict", 1, failed, 1)), effects(deliverLeft("conflict", "1", 2, 9)), []string{"conflict"}),
	caseRowHeld("a conflict notice whose forward failed twice goes a third time",
		then(sent, result("conflict", 1, failed, 1), result("conflict", 2, failed, 2)), effects(deliverLeft("conflict", "1", 3, 8)), []string{"conflict"}),
	{name: "a conflict notice published again after a failure goes to the controller at its first bound",
		events: then(sent, result("conflict", 1, failed, 1), result("conflict", 2, kept, 2), tick(14), tick(15)),
		want: map[int][]notice.Effect{3: effects(deliverLeft("conflict", "1", 2, 9)), 4: nil, 5: nil,
			6: effects(escalate("conflict", 3))},
		held: []string{"conflict"}, checkHeld: true},
	// holder_refusal_to_controller
	caseRow("a conflict notice its owner's session refuses for its mode goes to the controller",
		then(sent, result("conflict", 1, refused(notice.RefusedMode), 1)), effects(escalate("conflict", 2))),
	// denied_to_controller
	caseRow("a conflict notice whose forward the grant denies goes to the controller",
		then(sent, result("conflict", 1, refused(notice.RefusedDenied), 1)), effects(escalate("conflict", 2))),
}

// tableRows is every row of the table.
func tableRows() []row { return slices.Concat(plantRows, caseRows, expiryRows, conflictReplayRows) }

func TestStepMatchesTheModelsCases(t *testing.T) {
	t.Parallel()
	for _, r := range tableRows() {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			each, s := r.run()
			for i, want := range r.want {
				if got := each[i]; !reflect.DeepEqual(got, want) {
					t.Errorf("event %d (%+v): effects %+v, want %+v", i, r.events[i], got, want)
				}
			}
			if r.checkHeld {
				if got := ids(s); !reflect.DeepEqual(got, r.held) {
					t.Errorf("held after the last event %v, want %v", got, r.held)
				}
			}
		})
	}
}
