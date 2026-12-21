package notice_test

import (
	"math"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/notice"
)

// The table copies the events and the expected effects of the decide-checked examples of
// Cores/Notice/Cases.lean, Cores/Notice/ExpiryRows.lean and Cores/Notice/ConflictRows.lean and of
// each planted fault's control under Cores/Notice/Faults, and holds two rows of its own for the
// top of Go's clock (clockEdgeRows): role "1" is the recipient, up a running and eligible holder,
// ctlUp the controller up, the keep 10 ms and Envoy's expiry lag 5 ms, so the bound is 15 ms. A
// notice its recipient cannot take goes onto its issue page with one alert, and the core holds it
// no more, whoever the recipient is.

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

func issue(id string) notice.Effect { return notice.Effect{Kind: notice.Issue, ID: id} }
func alert(id string) notice.Effect { return notice.Effect{Kind: notice.Alert, ID: id} }

// onIssuePage is a move: the notice written on its issue with one alert.
func onIssuePage(id string) []notice.Effect { return effects(issue(id), alert(id)) }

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
	{name: "F1 a notice to a suspended owner goes onto its issue page at once",
		events: []notice.Event{ctlUp, role1(held(notice.Suspended)), raise("1", r1, notice.Plain, 1)},
		want:   map[int][]notice.Effect{2: onIssuePage("1")}, checkHeld: true},
	{name: "F2 a later notice to the same recipient is not fenced",
		events: []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0), result("1", 1, kept, 1), raise("2", r1, notice.Plain, 1),
			result("2", 1, kept, 2), tick(15), tick(16), result("2", 1, kept, 17)},
		want: map[int][]notice.Effect{4: effects(deliver("2", "1", 1)), 6: onIssuePage("1"), 7: onIssuePage("2"), 8: nil}},
	{name: "F3 a notice to a startable owner goes onto its issue page at the bound",
		events: []notice.Event{ctlUp, role1(startable), raise("1", r1, notice.Plain, 0), result("1", 1, kept, 1), tick(16)},
		want:   map[int][]notice.Effect{2: effects(deliver("1", "1", 1), start("1", r1)), 4: onIssuePage("1")}},
	{name: "F4 a notice to an owner that will not start goes onto its issue page",
		events: []notice.Event{ctlUp, role1(held(notice.NotStartable)), raise("1", r1, notice.Plain, 1)},
		want:   map[int][]notice.Effect{2: onIssuePage("1")}},
	{name: "F5 an owner whose tree lingers sends an answered notice onto its issue page",
		events: []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0), result("1", 1, kept, 1),
			notice.HolderEvent(r1, notice.Holder{State: notice.Running}, 2)},
		want: map[int][]notice.Effect{4: onIssuePage("1")}},
	{name: "F6 a notice to a role the core was told nothing of goes onto its issue page",
		events: []notice.Event{ctlUp, raise("1", notice.RoleTarget("7"), notice.Plain, 1)},
		want:   map[int][]notice.Effect{1: onIssuePage("1")}},
	{name: "F7 a holder that refuses the delivery mode sends the notice onto its issue page",
		events: []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0), result("1", 1, refused(notice.RefusedMode), 1)},
		want:   map[int][]notice.Effect{3: onIssuePage("1")}},
	{name: "F8 a denied forward sends the notice onto its issue page",
		events: []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0), result("1", 1, refused(notice.RefusedDenied), 1)},
		want:   map[int][]notice.Effect{3: onIssuePage("1")}},
	{name: "F9 a refused message goes onto its issue page",
		events: []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0), result("1", 1, refused(notice.RefusedMessage), 1)},
		want:   map[int][]notice.Effect{3: onIssuePage("1")}},
	{name: "F10 a failed publish goes again with no copy limit",
		events: []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0), result("1", 1, failed, 1), result("1", 2, failed, 2),
			result("1", 3, failed, 3), result("1", 4, failed, 4)},
		want: map[int][]notice.Effect{6: effects(deliverLeft("1", "1", 5, 6))}},
	{name: "F11 a publish Envoy keeps stays held",
		events:    []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0), result("1", 1, kept, 1)},
		want:      map[int][]notice.Effect{3: nil},
		held:      []string{"1"},
		checkHeld: true},
	{name: "F12 the owner notice of a suspended owner goes onto its issue page in its own step",
		events: []notice.Event{ctlUp, role1(held(notice.Suspended)), raise("1", r1, notice.Plain, 1)},
		want:   map[int][]notice.Effect{2: onIssuePage("1")}},
	{name: "C1 a notice to no controller goes onto its issue page at once",
		events: []notice.Event{raise("1", ctl, notice.Plain, 1)},
		want:   map[int][]notice.Effect{0: onIssuePage("1")}, checkHeld: true},
	{name: "C2 a notice the controller does not take by its bound goes onto its issue page",
		events: []notice.Event{ctlUp, raise("1", ctl, notice.Plain, 0), result("1", 1, kept, 1), tick(16)},
		want:   map[int][]notice.Effect{1: effects(escalate("1", 1)), 2: nil, 3: onIssuePage("1")}, checkHeld: true},
	{name: "C3 a notice with no controller registered goes onto its issue page",
		events: []notice.Event{raise("1", ctl, notice.Plain, 1)},
		want:   map[int][]notice.Effect{0: onIssuePage("1")}},
	{name: "R1 a role message to a released role is delivered and its role started",
		events: []notice.Event{ctlUp, role1(startable), raise("1", r1, notice.Plain, 1)},
		want:   map[int][]notice.Effect{2: effects(deliver("1", "1", 1), start("1", r1))}},
	{name: "R2 a message no session took by its bound goes onto its issue page",
		events: []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0), result("1", 1, kept, 1), tick(15)},
		want:   map[int][]notice.Effect{4: onIssuePage("1")}, checkHeld: true},
	{name: "R3 a conflict notice to a role nobody holds goes onto its issue page at once",
		events: []notice.Event{ctlUp, role1(held(notice.HolderNone)), raise("1", r1, notice.Plain, 1)},
		want:   map[int][]notice.Effect{2: onIssuePage("1")}},
	{name: "R3 a conflict notice to a failed claim goes onto its issue page",
		events: []notice.Event{ctlUp, role1(held(notice.NotStartable)), raise("1", r1, notice.Plain, 1)},
		want:   map[int][]notice.Effect{2: onIssuePage("1")}},
	{name: "U1 an upgrade notice its owner cannot take is written on the issue with one alert",
		events: []notice.Event{ctlUp, role1(held(notice.NotStartable)), raise("1", r1, notice.Upgrade, 1)},
		want:   map[int][]notice.Effect{2: onIssuePage("1")}},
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
	{name: "H1 a publish answered 200 holder whose takeover copy dead-letters goes onto its issue page",
		events: []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0), result("1", 1, stored, 1), expired("1", r1, 12), tick(16)},
		want:   map[int][]notice.Effect{3: nil, 4: onIssuePage("1"), 5: nil}, checkHeld: true},
	{name: "E3 a second dead letter of the controller's copy changes nothing",
		events: []notice.Event{ctlUp, raise("1", ctl, notice.Plain, 0), result("1", 1, kept, 1), expired("1", ctl, 12),
			expired("1", ctl, 13)},
		want: map[int][]notice.Effect{1: effects(escalate("1", 1)), 3: onIssuePage("1"), 4: nil}, checkHeld: true},
	{name: "E3 a dead letter of the controller's copy after the bound changes nothing",
		events: []notice.Event{ctlUp, raise("1", ctl, notice.Plain, 0), result("1", 1, kept, 1), tick(15), expired("1", ctl, 18)},
		want:   map[int][]notice.Effect{1: effects(escalate("1", 1)), 3: onIssuePage("1"), 4: nil}, checkHeld: true},
	{name: "E4 the controller's keep end alone moves nothing, and its take receipt ends the notice",
		events: []notice.Event{ctlUp, raise("1", ctl, notice.Plain, 0), result("1", 1, kept, 1), tick(10), taken("1", ctl, 12)},
		want:   map[int][]notice.Effect{3: nil, 4: nil}, checkHeld: true},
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
	caseRowHeld("a suspended recipient sends it onto its issue page, though the controller runs",
		[]notice.Event{ctlUp, role1(held(notice.Suspended)), raise("1", r1, notice.Plain, 0)}, onIssuePage("1"), nil),
	caseRow("a recipient not admitted sends it onto its issue page",
		[]notice.Event{ctlUp, role1(held(notice.NotAdmitted)), raise("1", r1, notice.Plain, 0)}, onIssuePage("1")),
	caseRow("a recipient that cannot start sends it onto its issue page",
		[]notice.Event{ctlUp, role1(held(notice.NotStartable)), raise("1", r1, notice.Plain, 0)}, onIssuePage("1")),
	caseRow("a recipient with no holder sends it onto its issue page",
		[]notice.Event{ctlUp, role1(held(notice.HolderNone)), raise("1", r1, notice.Plain, 0)}, onIssuePage("1")),
	caseRow("a recipient never told of sends it onto its issue page",
		[]notice.Event{ctlUp, raise("1", r1, notice.Plain, 0)}, onIssuePage("1")),
	caseRow("a running recipient that is not eligible sends it onto its issue page",
		[]notice.Event{ctlUp, role1(notice.Holder{State: notice.Running}), raise("1", r1, notice.Plain, 0)}, onIssuePage("1")),
	caseRowHeld("a recipient that cannot take it, with no controller, sends it onto its issue page",
		[]notice.Event{role1(held(notice.Suspended)), raise("1", r1, notice.Plain, 0)}, onIssuePage("1"), nil),
	caseRow("a notice addressed to a running controller is published to it",
		[]notice.Event{ctlUp, raise("1", ctl, notice.Plain, 0)}, effects(escalate("1", 1))),
	caseRowHeld("a notice addressed to a reported startable controller goes onto its issue page",
		[]notice.Event{notice.HolderEvent(ctl, startable, 0), raise("1", ctl, notice.Plain, 0)}, onIssuePage("1"), nil),
	caseRowHeld("a notice addressed to no controller goes onto its issue page",
		[]notice.Event{raise("1", ctl, notice.Plain, 0)}, onIssuePage("1"), nil),
	caseRow("an upgrade notice its recipient cannot take is written on the issue",
		[]notice.Event{ctlUp, role1(held(notice.NotStartable)), raise("1", r1, notice.Upgrade, 0)}, onIssuePage("1")),
	caseRow("an upgrade notice to the controller is written on the issue",
		[]notice.Event{ctlUp, raise("1", ctl, notice.Upgrade, 0)}, onIssuePage("1")),
	caseRow("an upgrade notice its recipient takes is delivered",
		[]notice.Event{ctlUp, role1(up), raise("1", r1, notice.Upgrade, 0)}, effects(deliver("1", "1", 1))),
	caseRow("a raise of a held id changes nothing", then(delivered, raise("1", r1, notice.Plain, 1)), nil),
	caseRow("before the recipient's bound nothing moves", then(answered, tick(14)), nil),
	caseRowHeld("at the recipient's bound it goes onto its issue page", then(answered, tick(15)), onIssuePage("1"), nil),
	caseRow("before its bound nothing moves a notice addressed to the controller",
		[]notice.Event{ctlUp, raise("1", ctl, notice.Plain, 0), result("1", 1, kept, 1), tick(14)}, nil),
	caseRow("at its bound a notice addressed to the controller goes onto its issue page",
		[]notice.Event{ctlUp, raise("1", ctl, notice.Plain, 0), result("1", 1, kept, 1), tick(15)}, onIssuePage("1")),
	caseRow("at its recipient's bound an upgrade notice is written on the issue",
		[]notice.Event{ctlUp, role1(up), raise("1", r1, notice.Upgrade, 0), result("1", 1, kept, 1), tick(15)}, onIssuePage("1")),
	caseRowHeld("a notice whose publish has no answer stays put at the bound", then(delivered, tick(15)), nil, []string{"1"}),
	caseRow("the answer that comes after the bound moves it onto its issue page",
		then(delivered, tick(15), result("1", 1, kept, 16)), onIssuePage("1")),
	caseRowHeld("a notice whose publish has no answer stays put when its recipient stops taking it",
		then(delivered, notice.HolderEvent(r1, notice.Holder{State: notice.Running}, 1)), nil, []string{"1"}),
	caseRow("the answer that comes after its recipient stopped taking it moves it onto its issue page",
		then(delivered, notice.HolderEvent(r1, notice.Holder{State: notice.Running}, 1), result("1", 1, kept, 2)), onIssuePage("1")),
	caseRow("a later notice to the same recipient is delivered at once", then(delivered, raise("2", r1, notice.Plain, 1)),
		effects(deliver("2", "1", 1))),
	caseRow("a later notice to the same recipient has its own bound",
		then(delivered, raise("2", r1, notice.Plain, 1), result("1", 1, kept, 1), result("2", 1, kept, 2), tick(15), tick(16)),
		onIssuePage("2")),
	{name: "a keep and a lag of 0: the publish waits for its answer", limits: notice.Limits{Grain: 1},
		events: delivered, want: lastOnly(delivered, effects(deliverLeft("1", "1", 1, 0)))},
	{name: "a keep and a lag of 0: the answer moves it onto its issue page", limits: notice.Limits{Grain: 1},
		events: then(delivered, result("1", 1, kept, 0)), want: lastOnly(then(delivered, result("1", 1, kept, 0)), onIssuePage("1"))},
	{name: "a keep and a lag of 0: a later answer finds nothing", limits: notice.Limits{Grain: 1},
		events: then(delivered, result("1", 1, kept, 0), result("1", 2, kept, 0)),
		want:   lastOnly(then(delivered, result("1", 1, kept, 0), result("1", 2, kept, 0)), nil), checkHeld: true},
	caseRowHeld("a publish answered 200 holder waits for its receipt", then(delivered, result("1", 1, stored, 1)), nil, []string{"1"}),
	caseRowHeld("the receipt ends it", then(delivered, result("1", 1, stored, 1), taken("1", r1, 2)), nil, nil),
	caseRowHeld("Envoy keeps it, so it waits", then(delivered, result("1", 1, kept, 1)), nil, []string{"1"}),
	caseRow("a refusal of the mode sends it onto its issue page",
		then(delivered, result("1", 1, refused(notice.RefusedMode), 1)), onIssuePage("1")),
	caseRow("a denied forward sends it onto its issue page",
		then(delivered, result("1", 1, refused(notice.RefusedDenied), 1)), onIssuePage("1")),
	caseRow("a refused message sends it onto its issue page",
		then(delivered, result("1", 1, refused(notice.RefusedMessage), 1)), onIssuePage("1")),
	caseRow("a refusal at the controller sends it onto its issue page",
		[]notice.Event{ctlUp, raise("1", ctl, notice.Plain, 0), result("1", 1, refused(notice.RefusedMessage), 1)}, onIssuePage("1")),
	caseRow("a failed publish at the bound moves it onto its issue page instead of going again",
		then(delivered, result("1", 1, failed, 1), result("1", 2, failed, 2), result("1", 3, failed, 15)), onIssuePage("1")),
	caseRowHeld("an answer to an earlier publish changes nothing",
		then(delivered, result("1", 1, failed, 1), result("1", 1, stored, 2)), nil, []string{"1"}),
	caseRow("a recipient made startable is started", then(answered, notice.HolderEvent(r1, startable, 2)), effects(start("1", r1))),
	caseRow("a recipient suspended sends it onto its issue page",
		then(answered, notice.HolderEvent(r1, held(notice.Suspended), 2)), onIssuePage("1")),
	caseRow("a recipient made ineligible sends it onto its issue page",
		then(answered, notice.HolderEvent(r1, notice.Holder{State: notice.Running}, 2)), onIssuePage("1")),
	caseRow("a recipient whose start fails while it waits sends it onto its issue page",
		then(answered, notice.HolderEvent(r1, held(notice.NotStartable), 2)), onIssuePage("1")),
	caseRow("a controller that stops sends a notice addressed to it onto its issue page",
		[]notice.Event{ctlUp, raise("1", ctl, notice.Plain, 0), result("1", 1, kept, 1), notice.HolderEvent(ctl, held(notice.HolderNone), 2)},
		onIssuePage("1")),
}

// keptAt1 is notice 1 raised to role 1, whose session runs, and kept by Envoy at 1; atHolder the
// same notice stored by the stream on the holder's agent subject at 1 (200 holder), its receipt
// owed; toCtl notice 1 raised to the controller, which runs; atController that notice kept by
// Envoy at 1.
var (
	keptAt1      = answered
	atHolder     = then(delivered, result("1", 1, stored, 1))
	toCtl        = []notice.Event{ctlUp, raise("1", ctl, notice.Plain, 0)}
	atController = then(toCtl, result("1", 1, kept, 1))
)

// The rows of Cores/Notice/ExpiryRows.lean: Envoy's dead letter of a recipient's kept copy and its
// receipt that a session took one, each row naming its theorem.
var expiryRows = []row{
	// dead_letter_in_time
	caseRowHeld("the recipient's dead letter before the bound sends it onto its issue page",
		then(keptAt1, expired("1", r1, 12)), onIssuePage("1"), nil),
	caseRowHeld("the bound after the recipient's dead letter changes nothing",
		then(keptAt1, expired("1", r1, 12), tick(15)), nil, nil),
	// dead_letter_by_existing_rules
	caseRowHeld("a dead letter writes an upgrade notice on its issue with one alert",
		[]notice.Event{ctlUp, role1(up), raise("1", r1, notice.Upgrade, 0), result("1", 1, kept, 1), expired("1", r1, 12)},
		onIssuePage("1"), nil),
	caseRowHeld("a dead letter with no controller sends the notice onto its issue page",
		[]notice.Event{role1(up), raise("1", r1, notice.Plain, 0), result("1", 1, kept, 1), expired("1", r1, 12)},
		onIssuePage("1"), nil),
	// envoy_down_bound
	caseRow("with no dead letter the keep's end moves nothing", then(keptAt1, tick(10)), nil),
	caseRowHeld("with no dead letter nothing moves before the bound", then(keptAt1, tick(14)), nil, []string{"1"}),
	caseRowHeld("with no dead letter the bound sends it onto its issue page", then(keptAt1, tick(15)), onIssuePage("1"), nil),
	// late_dead_letter_no_change
	caseRowHeld("a dead letter of the recipient's copy after the bound's move changes nothing",
		then(keptAt1, tick(15), expired("1", r1, 18)), nil, nil),
	caseRowHeld("a second dead letter changes nothing", then(keptAt1, expired("1", r1, 12), expired("1", r1, 13)), nil, nil),
	// taken_before_expiry
	caseRowHeld("Envoy's receipt that a later holder took the copy ends it", then(keptAt1, taken("1", r1, 5)), nil, nil),
	caseRowHeld("after Envoy's take receipt the bound changes nothing", then(keptAt1, taken("1", r1, 5), tick(15)), nil, nil),
	// holder_receipt_ends
	caseRowHeld("a publish answered 200 holder waits at its recipient", then(atHolder), nil, []string{"1"}),
	caseRowHeld("a publish answered 200 holder moves nothing before the bound", then(atHolder, tick(14)), nil, []string{"1"}),
	caseRowHeld("the holder's receipt ends it", then(atHolder, taken("1", r1, 5)), nil, nil),
	caseRowHeld("after the holder's receipt the bound writes nothing", then(atHolder, taken("1", r1, 5), tick(15)), nil, nil),
	// holder_dead_letter_to_issue
	caseRowHeld("the dead letter of a 200 holder publish's takeover copy sends it onto its issue page",
		then(atHolder, expired("1", r1, 12)), onIssuePage("1"), nil),
	caseRow("the bound after that dead letter changes nothing", then(atHolder, expired("1", r1, 12), tick(15)), nil),
	caseRowHeld("with no dead letter the bound sends a 200 holder publish onto its issue page",
		then(atHolder, tick(15)), onIssuePage("1"), nil),
	// controller_dead_letter
	caseRowHeld("the controller's dead letter sends a notice addressed to it onto its issue page",
		then(atController, expired("1", ctl, 12)), onIssuePage("1"), nil),
	caseRow("at the controller the keep's end moves nothing", then(atController, tick(10)), nil),
	caseRowHeld("at the controller nothing moves before the bound", then(atController, tick(14)), nil, []string{"1"}),
	caseRow("at the controller the bound sends it onto its issue page", then(atController, tick(15)), onIssuePage("1")),
	caseRowHeld("at the controller a dead letter of role 1's copy changes nothing", then(atController, expired("1", r1, 12)),
		nil, []string{"1"}),
	// taken_at_controller
	caseRowHeld("Envoy's receipt that a controller session took the copy ends it", then(atController, taken("1", ctl, 5)), nil, nil),
	caseRowHeld("after the controller's take receipt its bound writes nothing", then(atController, taken("1", ctl, 5), tick(15)), nil, nil),
	// dead_letter_while_awaiting
	caseRowHeld("a dead letter while the publish has no answer changes nothing",
		then(delivered, expired("1", r1, 12)), nil, []string{"1"}),
	caseRowHeld("the answer after that dead letter waits for the bound",
		then(delivered, expired("1", r1, 12), result("1", 1, kept, 13)), nil, []string{"1"}),
	caseRow("the bound after that answer sends it onto its issue page",
		then(delivered, expired("1", r1, 12), result("1", 1, kept, 13), tick(15)), onIssuePage("1")),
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
	caseRowHeld("with no keep left the bound sends it onto its issue page",
		then(delivered, result("1", 1, failed, 10), tick(15)), onIssuePage("1"), nil),
	caseRowHeld("with no keep left a dead letter sends it onto its issue page",
		then(delivered, result("1", 1, failed, 10), expired("1", r1, 12)), onIssuePage("1"), nil),
	// controller_republish_keeps_time_left
	caseRow("a notice addressed to the controller is published there asking for the whole keep", toCtl, effects(escalate("1", 1))),
	caseRow("a republish to the controller asks for the keep left: 7 after a failure at 3",
		then(toCtl, result("1", 1, failed, 3)), effects(escalateLeft("1", 2, 7))),
	caseRowHeld("a controller failure with no keep left publishes nothing and waits there",
		then(toCtl, result("1", 1, failed, 10)), nil, []string{"1"}),
	caseRowHeld("with no keep left at the controller nothing moves before its bound",
		then(toCtl, result("1", 1, failed, 10), tick(14)), nil, []string{"1"}),
	caseRowHeld("with no keep left at the controller its bound sends it onto its issue page",
		then(toCtl, result("1", 1, failed, 10), tick(15)), onIssuePage("1"), nil),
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
	grainRow("under one minute left, the dead letter sends it onto its issue page",
		[]notice.Event{result("1", 1, failed, 3_540_001), expired("1", r1, 3_660_000)}, onIssuePage("1")),
	grainRow("under one minute left, nothing moves a millisecond before the bound",
		[]notice.Event{result("1", 1, failed, 3_540_001), tick(7_199_999)}, nil),
	grainRow("under one minute left, the bound sends it onto its issue page",
		[]notice.Event{result("1", 1, failed, 3_540_001), tick(7_200_000)}, onIssuePage("1")),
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
// it goes onto its issue page only at the bound; a role with no claim, at the raise or while the
// notice waits, its publish answered; a released claim, which is the replay's pause that has ended
// too; a project's active pause, whose owner is not eligible, with its controller running or paused
// too, told in either order; a receipt that did not come in time and a forward that failed; a
// holder that refuses the delivery mode; and a forward the listener's grant denies. Whether the
// conflict is still owed is asked before the raise, since the core withdraws no notice.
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
	// no_subscriber_kept_then_issue
	{name: "a conflict notice to a live claim with no subscriber is kept, then goes onto its issue page at the bound",
		events:    then(conflictKept, tick(14), tick(15)),
		want:      map[int][]notice.Effect{2: effects(deliver("conflict", "1", 1)), 3: nil, 4: nil, 5: onIssuePage("conflict")},
		checkHeld: true},
	// no_claim_to_issue
	caseRowHeld("a conflict notice to an owner with no claim goes onto its issue page at once",
		[]notice.Event{ctlUp, role1(held(notice.HolderNone)), conflict}, onIssuePage("conflict"), nil),
	caseRowHeld("a conflict notice to an owner with no claim in a paused project goes onto its issue page at once",
		[]notice.Event{ctlUp, role1(notice.Holder{}), conflict}, onIssuePage("conflict"), nil),
	caseRowHeld("a conflict notice whose owner's claim goes while it waits goes onto its issue page",
		then(conflictKept, notice.HolderEvent(r1, held(notice.HolderNone), 2)), onIssuePage("conflict"), nil),
	caseRowHeld("a conflict notice whose owner's claim goes while it waits in a paused project goes onto its issue page",
		then(conflictKept, notice.HolderEvent(r1, notice.Holder{}, 2)), onIssuePage("conflict"), nil),
	// released_delivers_and_starts
	caseRow("a conflict notice to a released owner is delivered and the owner started",
		[]notice.Event{ctlUp, role1(startable), conflict}, effects(deliver("conflict", "1", 1), start("conflict", r1))),
	caseRowHeld("a conflict notice whose owner is released while it waits gets a start",
		then(sent, notice.HolderEvent(r1, startable, 1)), effects(start("conflict", r1)), []string{"conflict"}),
	// paused_to_issue
	caseRowHeld("a conflict notice to a paused owner whose controller runs goes onto its issue page",
		[]notice.Event{ctlUp, role1(paused), conflict}, onIssuePage("conflict"), nil),
	caseRowHeld("a conflict notice whose owner is paused while it waits goes onto its issue page",
		then(conflictKept, ownerPaused), onIssuePage("conflict"), nil),
	// paused_with_controller_to_issue
	caseRowHeld("a conflict notice to a live paused owner, its controller paused too, goes onto its issue page",
		[]notice.Event{notice.HolderEvent(ctl, paused, 0), role1(paused), conflict}, onIssuePage("conflict"), nil),
	caseRowHeld("a conflict notice to a paused owner with no session, its controller paused too, goes onto its issue page",
		[]notice.Event{notice.HolderEvent(ctl, paused, 0), role1(notice.Holder{State: notice.Startable}), conflict},
		onIssuePage("conflict"), nil),
	// paused_controller_first_never_published
	{name: "a pause told controller first while the conflict notice waits never publishes to the controller",
		events: then(conflictKept, ctlPaused, ownerPaused),
		want:   map[int][]notice.Effect{4: nil, 5: onIssuePage("conflict")}, checkHeld: true},
	// paused_owner_first_to_issue
	{name: "a pause told owner first sends the conflict notice onto its issue page, and the controller's pause changes nothing",
		events: conflictPaused,
		want:   map[int][]notice.Effect{4: onIssuePage("conflict"), 5: nil}, checkHeld: true},
	// not_delivered_publishes_again
	caseRowHeld("a conflict notice whose receipt did not come in time goes again",
		then(sent, result("conflict", 1, failed, 1)), effects(deliverLeft("conflict", "1", 2, 9)), []string{"conflict"}),
	caseRowHeld("a conflict notice whose forward failed twice goes a third time",
		then(sent, result("conflict", 1, failed, 1), result("conflict", 2, failed, 2)), effects(deliverLeft("conflict", "1", 3, 8)), []string{"conflict"}),
	{name: "a conflict notice published again after a failure goes onto its issue page at its bound",
		events: then(sent, result("conflict", 1, failed, 1), result("conflict", 2, kept, 2), tick(14), tick(15)),
		want: map[int][]notice.Effect{3: effects(deliverLeft("conflict", "1", 2, 9)), 4: nil, 5: nil,
			6: onIssuePage("conflict")},
		checkHeld: true},
	// holder_refusal_to_issue
	caseRowHeld("a conflict notice its owner's session refuses for its mode goes onto its issue page",
		then(sent, result("conflict", 1, refused(notice.RefusedMode), 1)), onIssuePage("conflict"), nil),
	// denied_to_issue
	caseRowHeld("a conflict notice whose forward the grant denies goes onto its issue page",
		then(sent, result("conflict", 1, refused(notice.RefusedDenied), 1)), onIssuePage("conflict"), nil),
}

// clockEdgeLimits keep a notice for under one grain: Cases.l's keep of 10 and lag of 5, and a
// grain of 60. lastAt is the last time notice.go's domain lets an event carry under them,
// MaxInt64 less the keep and the lag.
var clockEdgeLimits = notice.Limits{Keep: 10, Lag: 5, Grain: 60}

const lastAt = core.Time(math.MaxInt64) - 15

// subGrainFailure is notice 1 raised to running role 1 at at, and its publish failed at at.
func subGrainFailure(at core.Time) []notice.Event {
	return []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, at), result("1", 1, failed, at)}
}

// No Lean example states these rows: the same events at 0 and at lastAt, which the model, whose
// times are natural numbers, answers alike. With under one grain of keep left, a failed publish
// waits for its bound and is not published again, though at lastAt the clock plus a grain is past
// MaxInt64. TestStepAgreesWithLean holds both rows to the model too.
var clockEdgeRows = []row{
	{name: "a failed publish with under one grain of keep left waits for its bound",
		limits: clockEdgeLimits, events: subGrainFailure(0), want: lastOnly(subGrainFailure(0), nil),
		held: []string{"1"}, checkHeld: true},
	{name: "a failed publish with under one grain of keep left waits for its bound at the clock's last time",
		limits: clockEdgeLimits, events: subGrainFailure(lastAt), want: lastOnly(subGrainFailure(lastAt), nil),
		held: []string{"1"}, checkHeld: true},
}

func liveOnlyRaise(id string, k notice.Kind, at core.Time) notice.Event {
	e := raise(id, r1, k, at)
	e.LiveOnly = true
	return e
}

var liveOnlyRows = []row{
	{
		name: "live-only and ordinary notices use different eligibility for the same role",
		events: []notice.Event{
			role1(notice.Holder{State: notice.Running, Eligible: true, LiveEligible: true}),
			raise("ordinary", r1, notice.Plain, 0), result("ordinary", 1, stored, 1),
			liveOnlyRaise("live", notice.Plain, 1), result("live", 1, stored, 2),
			notice.HolderEvent(r1, notice.Holder{State: notice.Running, LiveEligible: true}, 3),
		},
		want:      map[int][]notice.Effect{3: effects(deliver("live", "1", 1)), 5: onIssuePage("ordinary")},
		held:      []string{"live"},
		checkHeld: true,
	},
	{
		name: "a holder becoming startable starts only for the ordinary notice",
		events: []notice.Event{
			role1(notice.Holder{State: notice.Running, Eligible: true, LiveEligible: true}),
			raise("ordinary", r1, notice.Plain, 0), liveOnlyRaise("live", notice.Upgrade, 0),
			notice.HolderEvent(r1, startable, 1), result("live", 1, failed, 2),
		},
		want: map[int][]notice.Effect{
			2: effects(deliver("live", "1", 1)), 3: effects(start("ordinary", r1)), 4: onIssuePage("live"),
		},
		held:      []string{"ordinary"},
		checkHeld: true,
	},
	caseRowHeld("a paused running role cannot receive a live-only raise",
		[]notice.Event{role1(notice.Holder{State: notice.Running}), liveOnlyRaise("live", notice.Plain, 1)},
		onIssuePage("live"), nil),
	caseRowHeld("a startable role cannot receive or start for a live-only raise",
		[]notice.Event{role1(startable), liveOnlyRaise("live", notice.Plain, 1)},
		onIssuePage("live"), nil),
}

var withdrawalRows = []row{
	caseRowHeld("a proven unsent retry is withdrawn without an effect",
		[]notice.Event{role1(up), raise("checks-red", r1, notice.Plain, 0), result("checks-red", 1, failed, 1),
			raise("waiting", r1, notice.Plain, 2), result("waiting", 1, stored, 3),
			notice.WithdrawUnsentEvent("checks-red", 4)},
		nil, []string{"waiting"}),
	{
		name:   "a proven unsent notice can be withdrawn with less than a grain left",
		limits: grainLimits,
		events: []notice.Event{
			role1(up), raise("checks-red", r1, notice.Plain, 0), result("checks-red", 1, failed, 9),
			notice.WithdrawUnsentEvent("checks-red", 10), tick(15),
		},
		want:      map[int][]notice.Effect{2: nil, 3: nil, 4: nil},
		checkHeld: true,
	},
}

// tableRows is every row of the table.
func tableRows() []row {
	return slices.Concat(plantRows, caseRows, expiryRows, conflictReplayRows, clockEdgeRows, liveOnlyRows, withdrawalRows)
}

func (r row) check(t *testing.T) {
	t.Helper()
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
}

func TestStepMatchesTheModelsCases(t *testing.T) {
	t.Parallel()
	for _, r := range tableRows() {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			r.check(t)
		})
	}
}
