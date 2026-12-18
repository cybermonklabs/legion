package notice_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/notice"
)

// The table copies the events and the expected effects of the decide-checked examples of
// Cores/Notice/Cases.lean and of each planted fault's control under Cores/Notice/Faults: role "1" is
// the recipient, up a running and eligible holder, ctlUp the controller up, and the keep 10 ms.

const keep = 10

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

func refused(why notice.Refusal) notice.Outcome {
	return notice.Outcome{Kind: notice.Refused, Why: why}
}

var (
	reached = notice.Outcome{Kind: notice.Reached}
	kept    = notice.Outcome{Kind: notice.Held}
	failed  = notice.Outcome{Kind: notice.Failed}
)

func deliver(id, role string, attempt int64) notice.Effect {
	return notice.Effect{Kind: notice.Deliver, ID: id, Role: role, Attempt: attempt}
}

func start(id string, t notice.Target) notice.Effect {
	return notice.Effect{Kind: notice.Start, ID: id, Target: t}
}

func escalate(id string, attempt int64) notice.Effect {
	return notice.Effect{Kind: notice.Escalate, ID: id, Attempt: attempt}
}

func issue(id string) notice.Effect  { return notice.Effect{Kind: notice.Issue, ID: id} }
func alert(id string) notice.Effect  { return notice.Effect{Kind: notice.Alert, ID: id} }
func outage(id string) notice.Effect { return notice.Effect{Kind: notice.Outage, ID: id} }

func effects(es ...notice.Effect) []notice.Effect { return es }

type row struct {
	name string
	// keep is the row's Limits.Keep: keep (10 ms) where it is 0, unless keepZero.
	keep     core.Time
	keepZero bool
	events   []notice.Event
	// want holds the effects of events[i] for each index the Lean checks; nil compares with Step's
	// nil.
	want map[int][]notice.Effect
	// held is the ids held after the last event, where checkHeld.
	held      []string
	checkHeld bool
}

// run applies r's events from the empty state and answers each event's effects and the last state.
func (r row) run() ([][]notice.Effect, notice.State) {
	l := notice.Limits{Keep: r.keep}
	if r.keep == 0 && !r.keepZero {
		l.Keep = keep
	}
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
		events: []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0), raise("2", r1, notice.Plain, 1), tick(10), tick(11)},
		want:   map[int][]notice.Effect{3: effects(deliver("2", "1", 1)), 5: effects(escalate("2", 2))}},
	{name: "F3 a notice to a startable owner goes to the controller at the keep's end",
		events: []notice.Event{ctlUp, role1(startable), raise("1", r1, notice.Plain, 0), tick(10)},
		want:   map[int][]notice.Effect{2: effects(deliver("1", "1", 1), start("1", r1)), 3: effects(escalate("1", 2))}},
	{name: "F4 a notice to an owner that will not start goes to the controller",
		events: []notice.Event{ctlUp, role1(held(notice.NotStartable)), raise("1", r1, notice.Plain, 1)},
		want:   map[int][]notice.Effect{2: effects(escalate("1", 1))}},
	{name: "F5 an owner whose tree lingers sends a held notice to the controller",
		events: []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0), notice.HolderEvent(r1, notice.Holder{State: notice.Running}, 1)},
		want:   map[int][]notice.Effect{3: effects(escalate("1", 2))}},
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
		want: map[int][]notice.Effect{6: effects(deliver("1", "1", 5))}},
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
	{name: "C2 a notice the controller does not take in its keep goes into the outage item",
		events: []notice.Event{notice.HolderEvent(ctl, startable, 0), raise("1", ctl, notice.Plain, 0), result("1", 1, kept, 1), tick(10)},
		want:   map[int][]notice.Effect{1: effects(escalate("1", 1), start("1", ctl)), 3: effects(outage("1"))}},
	{name: "C3 a notice with no controller registered is written into the outage item",
		events: []notice.Event{raise("1", ctl, notice.Plain, 1)},
		want:   map[int][]notice.Effect{0: effects(outage("1"))}},
	{name: "R1 a role message to a released role is delivered and its role started",
		events: []notice.Event{ctlUp, role1(startable), raise("1", r1, notice.Plain, 1)},
		want:   map[int][]notice.Effect{2: effects(deliver("1", "1", 1), start("1", r1))}},
	{name: "R2 a message no session took in its keep goes to the controller",
		events: []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0), tick(10)},
		want:   map[int][]notice.Effect{3: effects(escalate("1", 2))}},
	{name: "R3 a conflict notice to a role nobody holds goes to the controller at once",
		events: []notice.Event{ctlUp, role1(held(notice.HolderNone)), raise("1", r1, notice.Plain, 1)},
		want:   map[int][]notice.Effect{2: effects(escalate("1", 1))}},
	{name: "R3 a conflict notice to a failed claim goes to the controller",
		events: []notice.Event{ctlUp, role1(held(notice.NotStartable)), raise("1", r1, notice.Plain, 1)},
		want:   map[int][]notice.Effect{2: effects(escalate("1", 1))}},
	{name: "U1 an upgrade notice its owner cannot take is written on the issue with one alert",
		events: []notice.Event{ctlUp, role1(held(notice.NotStartable)), raise("1", r1, notice.Upgrade, 1)},
		want:   map[int][]notice.Effect{2: effects(issue("1"), alert("1"))}},
	{name: "a notice waits at its running recipient until the keep, not until the table's controller point",
		keep:   3_600_000,
		events: []notice.Event{ctlUp, role1(up), raise("1", r1, notice.Plain, 0), tick(1_880_000)},
		want:   map[int][]notice.Effect{3: nil}},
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

// The rows of Cores/Notice/Cases.lean: the model's behaviour by holder, keep, result and holder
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
	caseRow("before the recipient's keep ends nothing moves", then(delivered, tick(9)), nil),
	caseRow("at the recipient's keep it goes to the controller", then(delivered, tick(10)), effects(escalate("1", 2))),
	caseRow("before the controller's keep ends nothing moves", then(delivered, tick(10), tick(19)), nil),
	caseRow("at the controller's keep it goes into the outage item", then(delivered, tick(10), tick(20)), effects(outage("1"))),
	caseRow("at its recipient's keep an upgrade notice is written on the issue",
		[]notice.Event{ctlUp, role1(up), raise("1", r1, notice.Upgrade, 0), tick(10)}, effects(issue("1"), alert("1"))),
	{name: "a keep of 0 moves the notice through the controller into the outage item in one step", keepZero: true,
		events: delivered, want: lastOnly(delivered, effects(deliver("1", "1", 1), escalate("1", 2), outage("1")))},
	caseRowHeld("a session took it, so it leaves", then(delivered, result("1", 1, reached, 1)), nil, nil),
	caseRowHeld("Envoy keeps it, so it waits", then(delivered, result("1", 1, kept, 1)), nil, []string{"1"}),
	caseRow("a refusal of the mode sends it to the controller",
		then(delivered, result("1", 1, refused(notice.RefusedMode), 1)), effects(escalate("1", 2))),
	caseRow("a denied forward sends it to the controller",
		then(delivered, result("1", 1, refused(notice.RefusedDenied), 1)), effects(escalate("1", 2))),
	caseRow("a refused message sends it to the controller",
		then(delivered, result("1", 1, refused(notice.RefusedMessage), 1)), effects(escalate("1", 2))),
	caseRow("a refusal at the controller sends it into the outage item",
		[]notice.Event{ctlUp, raise("1", ctl, notice.Plain, 0), result("1", 1, refused(notice.RefusedMessage), 1)}, effects(outage("1"))),
	caseRow("a failed publish keeps its keep",
		then(delivered, result("1", 1, failed, 1), result("1", 2, failed, 2), tick(10)), effects(escalate("1", 4))),
	caseRowHeld("an answer to an earlier publish changes nothing",
		then(delivered, result("1", 1, failed, 1), result("1", 1, reached, 2)), nil, []string{"1"}),
	caseRow("a recipient made startable is started", then(delivered, notice.HolderEvent(r1, startable, 1)), effects(start("1", r1))),
	caseRow("a recipient suspended sends it to the controller",
		then(delivered, notice.HolderEvent(r1, held(notice.Suspended), 1)), effects(escalate("1", 2))),
	caseRow("a recipient made ineligible sends it to the controller",
		then(delivered, notice.HolderEvent(r1, notice.Holder{State: notice.Running}, 1)), effects(escalate("1", 2))),
	caseRow("a recipient whose start fails while it waits sends it to the controller",
		then(delivered, notice.HolderEvent(r1, held(notice.NotStartable), 1)), effects(escalate("1", 2))),
	caseRow("a controller that stops sends it into the outage item",
		[]notice.Event{ctlUp, raise("1", ctl, notice.Plain, 0), notice.HolderEvent(ctl, held(notice.HolderNone), 1)}, effects(outage("1"))),
}

// The conflict notice (a phase owner told that its pull request conflicts with its base) under each
// answer the delivery replay of the stall-notice model put to the outbox, as the theorems of
// Cores/Notice/ConflictRows.lean state them, each row naming its theorem: the owner's live session;
// a live claim whose topic no session holds, which is a running holder whose notice Envoy keeps, so
// the controller gets it only at the keep's end; a role with no claim, at the raise or while the
// notice waits; a released claim, which is the replay's pause that has ended too; a project's
// active pause, whose owner is not eligible, with its controller running or paused too, and told
// controller first as the runner tells it; a receipt that did not come in time and a forward that
// failed; a holder that refuses the delivery mode; and a forward the listener's grant denies.
// Whether the conflict is still owed is asked before the raise, since the core withdraws no notice.
var (
	conflict = raise("conflict", r1, notice.Plain, 0)
	paused   = notice.Holder{State: notice.Running}
	sent     = []notice.Event{ctlUp, role1(up), conflict}
)

var conflictReplayRows = []row{
	// live_reached
	{name: "the owner's live session takes the conflict notice", events: then(sent, result("conflict", 1, reached, 1)),
		want: map[int][]notice.Effect{2: effects(deliver("conflict", "1", 1)), 3: nil}, checkHeld: true},
	// no_subscriber_kept_then_controller
	{name: "a conflict notice to a live claim with no subscriber is kept, then goes to the controller at the keep's end",
		events: then(sent, result("conflict", 1, kept, 1), tick(9), tick(10)),
		want:   map[int][]notice.Effect{2: effects(deliver("conflict", "1", 1)), 3: nil, 4: nil, 5: effects(escalate("conflict", 2))},
		held:   []string{"conflict"}, checkHeld: true},
	// no_claim_to_controller
	caseRowHeld("a conflict notice to an owner with no claim goes to the controller at once",
		[]notice.Event{ctlUp, role1(held(notice.HolderNone)), conflict}, effects(escalate("conflict", 1)), []string{"conflict"}),
	caseRowHeld("a conflict notice to an owner with no claim in a paused project goes to the controller at once",
		[]notice.Event{ctlUp, role1(notice.Holder{}), conflict}, effects(escalate("conflict", 1)), []string{"conflict"}),
	caseRowHeld("a conflict notice whose owner's claim goes while it waits goes to the controller",
		then(sent, notice.HolderEvent(r1, held(notice.HolderNone), 1)), effects(escalate("conflict", 2)), []string{"conflict"}),
	// released_delivers_and_starts
	caseRow("a conflict notice to a released owner is delivered and the owner started",
		[]notice.Event{ctlUp, role1(startable), conflict}, effects(deliver("conflict", "1", 1), start("conflict", r1))),
	caseRowHeld("a conflict notice whose owner is released while it waits gets a start",
		then(sent, notice.HolderEvent(r1, startable, 1)), effects(start("conflict", r1)), []string{"conflict"}),
	// paused_to_controller
	caseRowHeld("a conflict notice to a paused owner whose controller runs goes to the controller",
		[]notice.Event{ctlUp, role1(paused), conflict}, effects(escalate("conflict", 1)), []string{"conflict"}),
	caseRowHeld("a conflict notice whose owner is paused while it waits goes to the controller",
		then(sent, notice.HolderEvent(r1, paused, 1)), effects(escalate("conflict", 2)), []string{"conflict"}),
	// paused_with_controller_to_outage
	caseRowHeld("a conflict notice to a live paused owner, its controller paused too, goes into the outage item",
		[]notice.Event{notice.HolderEvent(ctl, paused, 0), role1(paused), conflict}, effects(outage("conflict")), nil),
	caseRowHeld("a conflict notice to a paused owner with no session, its controller paused too, goes into the outage item",
		[]notice.Event{notice.HolderEvent(ctl, paused, 0), role1(notice.Holder{State: notice.Startable}), conflict},
		effects(outage("conflict")), nil),
	// paused_controller_first_never_published
	{name: "a pause told controller first while the conflict notice waits never publishes to the controller",
		events: then(sent, notice.HolderEvent(ctl, paused, 1), notice.HolderEvent(r1, paused, 1)),
		want:   map[int][]notice.Effect{3: nil, 4: effects(outage("conflict"))}, checkHeld: true},
	// paused_owner_first_publishes
	{name: "a pause told owner first publishes to the paused controller, then the outage item",
		events: then(sent, notice.HolderEvent(r1, paused, 1), notice.HolderEvent(ctl, paused, 1)),
		want:   map[int][]notice.Effect{3: effects(escalate("conflict", 2)), 4: effects(outage("conflict"))}, checkHeld: true},
	// not_delivered_publishes_again
	caseRowHeld("a conflict notice whose receipt did not come in time goes again",
		then(sent, result("conflict", 1, failed, 1)), effects(deliver("conflict", "1", 2)), []string{"conflict"}),
	caseRowHeld("a conflict notice whose forward failed twice goes a third time",
		then(sent, result("conflict", 1, failed, 1), result("conflict", 2, failed, 2)), effects(deliver("conflict", "1", 3)), []string{"conflict"}),
	{name: "a conflict notice published again after a failure goes to the controller at its first keep's end",
		events: then(sent, result("conflict", 1, failed, 1), tick(9), tick(10)),
		want: map[int][]notice.Effect{3: effects(deliver("conflict", "1", 2)), 4: nil,
			5: effects(escalate("conflict", 3))},
		held: []string{"conflict"}, checkHeld: true},
	// holder_refusal_to_controller
	caseRow("a conflict notice its owner's session refuses for its mode goes to the controller",
		then(sent, result("conflict", 1, refused(notice.RefusedMode), 1)), effects(escalate("conflict", 2))),
	// denied_to_controller
	caseRow("a conflict notice whose forward the grant denies goes to the controller",
		then(sent, result("conflict", 1, refused(notice.RefusedDenied), 1)), effects(escalate("conflict", 2))),
}

func TestStepMatchesTheModelsCases(t *testing.T) {
	t.Parallel()
	for _, r := range slices.Concat(plantRows, caseRows, conflictReplayRows) {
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
