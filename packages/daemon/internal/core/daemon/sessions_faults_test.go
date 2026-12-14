package daemon_test

import (
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
	"github.com/sjawhar/legion/daemon/internal/core/sessions"
)

// composedFault names one wrong rule of the composed step's routing.
type composedFault string

const (
	// The four rules of the routing before its queue, each a planted fault: an older request applied
	// after a newer one, a commit that leaves requests out, an owner told before the core that opened
	// its obligation acts, and a core's effects leaving out of the order it made them.
	lifoQueue           composedFault = "the step applies the newest waiting request first"
	partialCommit       composedFault = "a step past its requests commits what it applied and passes the rest out"
	foreignCheckAtPoint composedFault = "another core's obligation is owner-checked at its work point"
	immediateRequests   composedFault = "a request is applied when it is made, before the effects made after it"
	// Further planted faults of the comparison.
	dropWake         composedFault = "the routing drops the sessions core's wake"
	dropWork         composedFault = "the routing drops the delivery core's work"
	dropOpen         composedFault = "the routing drops the sessions core's Open"
	wakeAsNotice     composedFault = "the routing gives the delivery core a wake as a notice_ready"
	requestPassesOut composedFault = "a request passes out though the step may apply it"
	waitToDelivery   composedFault = "a declared wait's work point goes to the delivery core"
	waitCheckFirst   composedFault = "the owner check of a declared wait's work point runs before the sessions core acts"
	checkUnqueued    composedFault = "the owner check of a declared wait runs before its work point is queued"
	emptyStateList   composedFault = "the step answers a list of the state empty and not nil"
	emptyEffectList  composedFault = "the step answers a list inside an effect empty and not nil"
	// The controls of the fixed cases.
	dropUp        composedFault = "the routing drops the sessions core's up"
	dropDown      composedFault = "the routing drops the sessions core's down"
	dropFacts     composedFault = "the routing drops the sessions core's facts"
	dropTell      composedFault = "the routing drops the sessions core's tell"
	dropNeed      composedFault = "the routing drops the delivery core's need"
	dropNoNeed    composedFault = "the routing drops the delivery core's no_need"
	dropReplace   composedFault = "the routing drops the delivery core's replace"
	dropFail      composedFault = "the routing drops the delivery core's fail"
	dropProgress  composedFault = "the routing drops the delivery core's progress"
	dropWaitEnded composedFault = "the routing drops the delivery core's wait_ended"
	waitUnrouted  composedFault = "the sessions core's Open, Close and Moot pass out unrouted"
)

var everyComposedFault = []composedFault{lifoQueue, partialCommit, foreignCheckAtPoint, immediateRequests, dropWake,
	dropWork, dropOpen, wakeAsNotice, requestPassesOut, waitToDelivery, waitCheckFirst, checkUnqueued, emptyStateList,
	emptyEffectList, dropUp, dropDown, dropFacts, dropTell, dropNeed, dropNoNeed, dropReplace, dropFail, dropProgress,
	dropWaitEnded, waitUnrouted}

// budget is StepSessions's: l.Requests for each agent either core of s holds, and once more.
func budget(l daemon.SessionsLimits, s daemon.SessionsState) int64 {
	return l.Requests * int64(1+len(s.Sessions.Agents)+len(s.Delivery.Delivery.Sessions))
}

// The request each drop fault drops, by the kind of the effect that makes it.
var droppedRequest = map[composedFault]string{
	dropWake: string(sessions.EffectWake), dropUp: string(sessions.EffectUp), dropDown: string(sessions.EffectDown),
	dropFacts: string(sessions.EffectFacts), dropTell: string(sessions.EffectTell),
	dropWork: string(delivery.EffectWork), dropNeed: string(delivery.EffectNeed), dropNoNeed: string(delivery.EffectNoNeed),
	dropReplace: string(delivery.EffectReplace), dropFail: string(delivery.EffectFail),
	dropProgress: string(delivery.EffectProgress), dropWaitEnded: string(delivery.EffectWaitEnded),
}

// A traceEntry is one act of the routing: a request made or applied (by its sender's number, and the
// obligation of a work point), or an owner check, with the requests waiting then and whether a point
// event made it.
type traceEntry struct {
	act       string // "made", "applied" or "check"
	sender    string // "sessions", "delivery" or "step" (a work point or a telling)
	seq       int
	ref       daemon.ID
	workPoint bool
	waiting   int
	atPoint   bool
}

type tracedStepFunc func(daemon.SessionsLimits, daemon.SessionsState, daemon.SessionsEvent) (daemon.SessionsState, []daemon.SessionsEffect, []traceEntry)

func composedFaultedStep(f composedFault) composedStepFunc { return composedCopy(f, nil) }

func composedCopy(f composedFault, saw func(string)) composedStepFunc {
	step := composedTraced(f, saw)
	return func(l daemon.SessionsLimits, s daemon.SessionsState, e daemon.SessionsEvent) (daemon.SessionsState, []daemon.SessionsEffect) {
		next, effects, _ := step(l, s, e)
		return next, effects
	}
}

// composedTraced is a copy of StepSessions's rules, built from the exported steps of both cores, the
// delivery core's place and the table, with the wrong rule f in place of its right one, that also
// answers the trace of its acts; saw, where not nil, hears the name of each branch the copy takes.
// TestComposedCopyIsTheStepWithoutItsFault pins the copy with no wrong rule to StepSessions, so a
// faulted step differs from StepSessions only where its fault does, and the branches and the trace
// the copy names are the step's.
func composedTraced(f composedFault, saw func(string)) tracedStepFunc {
	if saw == nil {
		saw = func(string) {}
	}
	return func(l daemon.SessionsLimits, s daemon.SessionsState, e daemon.SessionsEvent) (daemon.SessionsState, []daemon.SessionsEffect, []traceEntry) {
		c := &faultedComposing{f: f, saw: saw, l: l, s: s}
		var checks []pendingCheck
		switch e.Kind {
		case daemon.SessionsCoreEvent:
			c.sessions(e.Sessions)
		case daemon.SessionsDeliveryEvent:
			if e.Delivery.Kind == delivery.EventRestart {
				saw("delivery restart to its place")
			}
			if e.Delivery.Kind == delivery.EventAgentState && slices.ContainsFunc(s.Delivery.Delivery.Pending, func(p delivery.Pending) bool {
				return p.ID == e.Delivery.AgentState.Effect && p.Kind == delivery.EffectAskState
			}) {
				saw("delivery agent_state answers its ask")
			}
			c.delivery(daemon.NewDeliveryCoreEvent(e.Delivery))
		case daemon.SessionsPointEvent:
			switch {
			case e.Point.Kind == daemon.TablePoint:
				checks = c.point(e.Point)
			case e.Point.Kind == daemon.TableOwnerCheck && !ownKind(e.Point.Ref.Kind):
				saw("owner check event of another core's obligation")
				checks = []pendingCheck{{at: e.Point.At, ref: e.Point.Ref}}
			case e.Point.Kind == daemon.TableOwnerCheck:
				saw("owner check event of a core of the step is ignored")
			default:
				saw("point event that is no point")
			}
		default:
			saw("event of no kind")
		}
		fuel := budget(l, s)
		if !c.drain(&fuel) {
			return c.refuse(s)
		}
		for _, k := range checks {
			c.ownerCheck(k)
			if !c.drain(&fuel) {
				return c.refuse(s)
			}
		}
		switch {
		case f == emptyStateList && c.s.Sessions.Pending == nil:
			c.s.Sessions.Pending = []sessions.Pending{}
		case f == emptyEffectList:
			for i := range c.out {
				if c.out[i].Core == "sessions" && c.out[i].Sessions.SavedWork.Manifest == nil {
					c.out[i].Sessions.SavedWork.Manifest = []sessions.SavedCopy{}
					break
				}
			}
		}
		return c.s, c.out, c.trace
	}
}

func ownKind(kind string) bool {
	return kind == delivery.KindDeliver || kind == delivery.KindNotice || kind == sessions.KindWait
}

type requestTo int

const (
	toSessionsCore requestTo = iota
	toDeliveryCore
	toTelling
)

type queuedRequest struct {
	to        requestTo
	sessions  sessions.Event
	delivery  delivery.Event
	at        core.Time
	ref       daemon.ID
	who, to_  string
	sender    string
	seq       int
	byRequest bool
	// madeBy is the effect of its sender core that made the request, which partialCommit passes out.
	madeByS sessions.Effect
	madeByD delivery.Effect
}

type pendingCheck struct {
	at      core.Time
	ref     daemon.ID
	atPoint bool
}

type faultedComposing struct {
	f        composedFault
	saw      func(string)
	l        daemon.SessionsLimits
	s        daemon.SessionsState
	out      []daemon.SessionsEffect
	queue    []queuedRequest
	trace    []traceEntry
	seq      int
	applying int
}

// refuse answers the refused step: the state before it and the one effect Overflow; partialCommit
// commits what it applied and passes the waiting requests out as their cores' effects.
func (c *faultedComposing) refuse(s daemon.SessionsState) (daemon.SessionsState, []daemon.SessionsEffect, []traceEntry) {
	c.saw("step refused: its requests pass the limit")
	if c.f != partialCommit {
		return s, []daemon.SessionsEffect{{Core: "step", Overflow: budget(c.l, s)}}, c.trace
	}
	for _, r := range c.queue {
		switch r.sender {
		case "sessions":
			c.out = append(c.out, daemon.SessionsEffect{Core: "sessions", Sessions: r.madeByS})
		case "delivery":
			c.out = append(c.out, daemon.SessionsEffect{Core: "delivery", Delivery: r.madeByD})
		}
	}
	return c.s, c.out, c.trace
}

// make makes r, a request of sender.
func (c *faultedComposing) make(r queuedRequest) {
	r.seq = c.seq
	c.seq++
	r.byRequest = c.applying > 0
	c.trace = append(c.trace, traceEntry{act: "made", sender: r.sender, seq: r.seq})
	switch {
	case c.f == requestPassesOut && r.sender == "sessions":
		c.out = append(c.out, daemon.SessionsEffect{Core: "sessions", Sessions: r.madeByS})
	case c.f == requestPassesOut && r.sender == "delivery":
		c.out = append(c.out, daemon.SessionsEffect{Core: "delivery", Delivery: r.madeByD})
	case c.f == immediateRequests:
		c.apply(r)
	default:
		c.queue = append(c.queue, r)
	}
}

func (c *faultedComposing) drain(fuel *int64) bool {
	for len(c.queue) > 0 {
		if *fuel <= 0 {
			return false
		}
		*fuel--
		var r queuedRequest
		if c.f == lifoQueue {
			r = c.queue[len(c.queue)-1]
			c.queue = c.queue[:len(c.queue)-1]
		} else {
			r = c.queue[0]
			c.queue = c.queue[1:]
		}
		c.apply(r)
	}
	return true
}

func (c *faultedComposing) apply(r queuedRequest) {
	c.trace = append(c.trace, traceEntry{act: "applied", sender: r.sender, seq: r.seq, ref: r.ref,
		workPoint: r.sender == "step" && r.to != toTelling})
	if r.byRequest {
		c.saw("request made by a request")
	}
	c.applying++
	defer func() { c.applying-- }()
	switch r.to {
	case toSessionsCore:
		if r.sender == "delivery" {
			c.saw("delivery " + string(r.sessions.Kind) + " applied to the sessions core")
			c.sessions(r.sessions)
			return
		}
		c.saw("wait work point to the sessions core")
		c.sessions(r.sessions)
		if _, held := find(c.s.Delivery.Table, r.ref); held {
			c.saw("wait work point leaves the wait open")
		} else {
			c.saw("wait work point ends the wait")
		}
	case toDeliveryCore:
		if r.sender == "sessions" {
			c.saw("sessions request " + string(r.delivery.Kind) + " applied to the delivery core")
		} else {
			c.saw(r.ref.Kind + " work point to the delivery core")
		}
		c.delivery(daemon.NewDeliveryCoreEvent(r.delivery))
	case toTelling:
		c.saw(r.who + " notice telling")
		id := "tell:" + r.who + ":" + r.ref.Kind + ":" + r.ref.Subject + ":" + strconv.FormatInt(r.ref.Episode, 10)
		if !slices.ContainsFunc(c.s.Delivery.Tellings, func(t daemon.Telling) bool { return t.Notice == id }) {
			c.s.Delivery.Tellings = append(slices.Clone(c.s.Delivery.Tellings), daemon.Telling{Notice: id, Ref: r.ref})
		}
		c.delivery(daemon.NewDeliveryCoreEvent(delivery.NewNoticeReady(r.at, delivery.NoticeReady{Notice: id, To: r.to_,
			Cause: r.who, Telling: true})))
	}
}

func (c *faultedComposing) sessions(e sessions.Event) {
	next, out := sessions.Step(c.l.Sessions, c.s.Sessions, e)
	c.s.Sessions = next
	at := next.Now
	for _, f := range out {
		switch {
		case (f.Kind == sessions.EffectOpen || f.Kind == sessions.EffectClose || f.Kind == sessions.EffectMoot) && c.f != waitUnrouted:
			c.saw("sessions " + string(f.Kind) + " to the table")
			switch {
			case f.Kind == sessions.EffectOpen && c.f == dropOpen:
			case f.Kind == sessions.EffectOpen:
				c.table(daemon.OpenEvent(at, f.Open))
			case f.Kind == sessions.EffectClose:
				if f.Close.Outcome == "woken" {
					c.saw("sessions close woken to the table")
				}
				c.table(daemon.CloseEvent(at, f.Close))
			default:
				c.table(daemon.MootEvent(at, f.Moot))
			}
		default:
			d, ok := sessionsRequestEvent(at, f)
			if !ok {
				c.saw("sessions effect passes out")
				c.out = append(c.out, daemon.SessionsEffect{Core: "sessions", Sessions: f})
				continue
			}
			if droppedRequest[c.f] == string(f.Kind) {
				continue
			}
			if c.f == wakeAsNotice && f.Kind == sessions.EffectWake {
				d = delivery.NewNoticeReady(at, delivery.NoticeReady{Notice: f.Wake.Task, To: f.Wake.Agent, Cause: "wake"})
			}
			c.make(queuedRequest{to: toDeliveryCore, delivery: d, sender: "sessions", madeByS: f})
		}
	}
}

// sessionsRequestEvent is the delivery core's event for a request of the sessions core.
func sessionsRequestEvent(at core.Time, f sessions.Effect) (delivery.Event, bool) {
	switch f.Kind {
	case sessions.EffectUp:
		return delivery.NewUp(at, delivery.Up{Agent: f.Up.Agent, Launch: f.Up.Launch, Abandoned: f.Up.Abandoned}), true
	case sessions.EffectDown:
		return delivery.NewDown(at, delivery.Down{Agent: f.Down.Agent, Launch: f.Down.Launch, Cause: f.Down.Cause,
			OOM: f.Down.OOM, Cut: f.Down.Cut}), true
	case sessions.EffectFacts:
		x := f.Facts.Facts
		return delivery.NewFacts(at, f.Facts.Agent, delivery.Facts{Launch: x.Launch, Ready: x.Ready, Sendable: x.Sendable,
			Recipient: x.Recipient, Blocked: x.Blocked, Frozen: x.Frozen, Controller: x.Controller, Owner: x.Owner,
			Owners: x.Owners, Waiting: x.Waiting, Role: x.Role}), true
	case sessions.EffectTell:
		return delivery.NewNoticeReady(at, delivery.NoticeReady{Notice: f.Tell.Notice, To: f.Tell.To, Issue: f.Tell.Issue,
			Cause: f.Tell.Cause}), true
	case sessions.EffectWake:
		return delivery.NewTaskReady(at, delivery.TaskReady{Task: f.Wake.Task, Agent: f.Wake.Agent, Run: f.Wake.Run,
			Wait: f.Wake.Wait}), true
	}
	return delivery.Event{}, false
}

// deliveryRequestEvent is the sessions core's event for a request of the delivery core.
func deliveryRequestEvent(at core.Time, f delivery.Effect) (sessions.Event, bool) {
	switch f.Kind {
	case delivery.EffectNeed:
		return sessions.NewNeed(at, f.Need.Agent, f.Need.Ref), true
	case delivery.EffectNoNeed:
		return sessions.NewNoNeed(at, f.Need.Agent, f.Need.Ref), true
	case delivery.EffectReplace:
		return sessions.NewReplace(at, sessions.ReplaceAsked{Agent: f.Replace.Agent, Launch: f.Replace.Launch,
			When: f.Replace.When, Reason: f.Replace.Reason}), true
	case delivery.EffectFail:
		return sessions.NewFail(at, sessions.Fail{Agent: f.Fail.Agent, Launch: f.Fail.Launch, Cause: f.Fail.Cause}), true
	case delivery.EffectProgress:
		return sessions.NewProgress(at, f.Agent), true
	case delivery.EffectWork:
		return sessions.NewWork(at, f.Agent, sessions.Work{Busy: f.Work.Busy, Owes: f.Work.Owes, Queued: f.Work.Queued,
			Quiet: f.Work.Quiet}), true
	case delivery.EffectWaitEnded:
		return sessions.NewWaitEnded(at, sessions.WaitEnded{Agent: f.WaitEnded.Agent, Cause: f.WaitEnded.Cause,
			Task: f.WaitEnded.Task}), true
	}
	return sessions.Event{}, false
}

func (c *faultedComposing) delivery(e daemon.DeliveryEvent) {
	next, out := daemon.StepDelivery(c.l.Delivery, c.s.Delivery, e)
	c.s.Delivery = next
	at := next.Delivery.Now
	for _, f := range out {
		if f.Core == "delivery" {
			if e, ok := deliveryRequestEvent(at, f.Delivery); ok {
				if droppedRequest[c.f] != string(f.Delivery.Kind) {
					c.make(queuedRequest{to: toSessionsCore, sessions: e, sender: "delivery", madeByD: f.Delivery})
				}
				continue
			}
		}
		c.saw("delivery place effect " + f.Core + " passes out")
		c.out = append(c.out, daemon.SessionsEffect{Core: f.Core, Delivery: f.Delivery, Table: f.Table})
	}
}

func (c *faultedComposing) table(e daemon.TableEvent) {
	t, out := daemon.StepTable(c.l.Delivery.Table, c.s.Delivery.Table, e)
	c.s.Delivery.Table = t
	for _, g := range out {
		c.passTable(g)
	}
}

func (c *faultedComposing) passTable(g daemon.TableEffect) {
	c.saw("table effect " + string(g.Kind) + " passes out")
	c.out = append(c.out, daemon.SessionsEffect{Core: "table", Table: g})
}

func (c *faultedComposing) tellLater(at core.Time, ref daemon.ID, who, to string) {
	c.make(queuedRequest{to: toTelling, at: at, ref: ref, who: who, to_: to, sender: "step"})
}

func (c *faultedComposing) point(e daemon.TableEvent) []pendingCheck {
	t, out := daemon.StepTable(c.l.Delivery.Table, c.s.Delivery.Table, e)
	c.s.Delivery.Table = t
	if len(out) == 0 {
		c.saw("point the table ignores")
	}
	var checks []pendingCheck
	for _, g := range out {
		wait := g.Ref.Kind == sessions.KindWait
		switch {
		case g.Kind == daemon.AtWorkPoint && (g.Ref.Kind == delivery.KindDeliver || g.Ref.Kind == delivery.KindNotice ||
			(wait && c.f == waitToDelivery)):
			c.make(queuedRequest{to: toDeliveryCore, ref: g.Ref, sender: "step",
				delivery: delivery.NewWorkPoint(e.At, g.Ref.Kind, g.Ref.Subject, g.Ref.Episode)})
			checks = append(checks, pendingCheck{at: e.At, ref: g.Ref, atPoint: true})
		case g.Kind == daemon.AtWorkPoint && wait:
			if c.f == checkUnqueued {
				c.ownerCheck(pendingCheck{at: e.At, ref: g.Ref, atPoint: true})
			}
			c.make(queuedRequest{to: toSessionsCore, ref: g.Ref, sender: "step",
				sessions: sessions.NewWorkPoint(e.At, g.Ref.Kind, g.Ref.Subject, g.Ref.Episode)})
			if c.f == waitCheckFirst || c.f == checkUnqueued {
				if c.f == waitCheckFirst {
					c.ownerCheck(pendingCheck{at: e.At, ref: g.Ref, atPoint: true})
				}
				continue
			}
			checks = append(checks, pendingCheck{at: e.At, ref: g.Ref, atPoint: true})
		case g.Kind == daemon.AtWorkPoint:
			c.saw("work point of another core passes out")
			c.passTable(g)
			if c.f == foreignCheckAtPoint {
				checks = append(checks, pendingCheck{at: e.At, ref: g.Ref, atPoint: true})
			}
		case g.Kind == daemon.OwnerNotice:
			c.tellLater(e.At, g.Ref, "owner", g.To)
		case g.Kind == daemon.ControllerNotice:
			c.tellLater(e.At, g.Ref, "controller", "")
		default:
			c.passTable(g)
		}
	}
	return checks
}

func (c *faultedComposing) ownerCheck(k pendingCheck) {
	c.trace = append(c.trace, traceEntry{act: "check", ref: k.ref, waiting: len(c.queue), atPoint: k.atPoint})
	switch {
	case !ownKind(k.ref.Kind):
		c.saw("owner check of another core's obligation")
	case len(c.queue) == 0 && slices.ContainsFunc(c.trace, func(t traceEntry) bool {
		return t.act == "applied" && t.workPoint && t.ref == k.ref
	}):
		c.saw("owner check after its core acted")
	}
	t, out := daemon.StepTable(c.l.Delivery.Table, c.s.Delivery.Table, daemon.OwnerCheckEvent(k.at, k.ref))
	c.s.Delivery.Table = t
	for _, h := range out {
		if h.Kind == daemon.OwnerNotice {
			c.tellLater(k.at, h.Ref, "owner", h.To)
			continue
		}
		c.passTable(h)
	}
}

// The rules of the routing a trace can break, each one of the findings its planted fault puts back.
var routeRules = []struct {
	name  string
	fault composedFault
	holds func(l daemon.SessionsLimits, s, next daemon.SessionsState, effects []daemon.SessionsEffect, trace []traceEntry) bool
}{
	{"requests are applied in the order they were made", lifoQueue, madeOrderKept},
	{"a step applies every request it makes once and within its budget, or is refused whole", partialCommit, allOrNothing},
	{"an owner is told only after the core that opened its obligation acted on it", foreignCheckAtPoint, ownerCheckedAfterCore},
	{"an owner is told only after the core that opened its obligation acted on it", checkUnqueued, ownerCheckedAfterCore},
	{"each core's effects leave in the order it made them", immediateRequests, identitiesInOrder},
}

func madeOrderKept(_ daemon.SessionsLimits, _, _ daemon.SessionsState, _ []daemon.SessionsEffect, trace []traceEntry) bool {
	last := -1
	for _, t := range trace {
		if t.act != "applied" {
			continue
		}
		if t.seq <= last {
			return false
		}
		last = t.seq
	}
	return true
}

func allOrNothing(l daemon.SessionsLimits, s, next daemon.SessionsState, effects []daemon.SessionsEffect, trace []traceEntry) bool {
	var made, applied []int
	for _, t := range trace {
		switch t.act {
		case "made":
			made = append(made, t.seq)
		case "applied":
			applied = append(applied, t.seq)
		}
	}
	slices.Sort(applied)
	if slices.Equal(made, applied) {
		return int64(len(applied)) <= budget(l, s) &&
			!slices.ContainsFunc(effects, func(f daemon.SessionsEffect) bool { return f.Core == "step" })
	}
	return reflect.DeepEqual(next, s) && reflect.DeepEqual(effects, []daemon.SessionsEffect{{Core: "step", Overflow: budget(l, s)}})
}

// ownerCheckedAfterCore: an owner check of an obligation of a core of the step comes after that
// core applied its work point and with no request waiting; another core's obligation is owner-checked
// only at the runner's owner check event.
func ownerCheckedAfterCore(_ daemon.SessionsLimits, _, _ daemon.SessionsState, _ []daemon.SessionsEffect, trace []traceEntry) bool {
	for i, t := range trace {
		if t.act != "check" {
			continue
		}
		if !ownKind(t.ref.Kind) {
			if t.atPoint {
				return false
			}
			continue
		}
		acted := slices.ContainsFunc(trace[:i], func(x traceEntry) bool {
			return x.act == "applied" && x.workPoint && x.ref == t.ref
		})
		if t.waiting > 0 || !acted {
			return false
		}
	}
	return true
}

func identitiesInOrder(_ daemon.SessionsLimits, _, _ daemon.SessionsState, effects []daemon.SessionsEffect, _ []traceEntry) bool {
	last := map[string]core.EffectID{}
	for _, f := range effects {
		var id core.EffectID
		switch f.Core {
		case "sessions":
			id = f.Sessions.ID
		case "delivery":
			id = f.Delivery.ID
		case "table":
			id = f.Table.ID
		default:
			continue
		}
		if n, ok := last[f.Core]; ok && id <= n {
			return false
		}
		last[f.Core] = id
	}
	return true
}

// firstBrokenRule is the first event of the fixed composed sequences, run by step from the state the
// unchanged step reached, at which the trace or the answer of step breaks the rule holds; ok is false
// where none does.
func firstBrokenRule(step tracedStepFunc, holds func(daemon.SessionsLimits, daemon.SessionsState, daemon.SessionsState, []daemon.SessionsEffect, []traceEntry) bool) (uint64, int, bool) {
	for _, run := range fixedComposedSequences() {
		s := run.start
		for i, e := range run.events {
			next, effects, trace := step(run.limits, s, e)
			if !holds(run.limits, s, next, effects, trace) {
				return run.seed, i, true
			}
			s, _ = daemon.StepSessions(run.limits, s, e)
		}
	}
	return 0, 0, false
}

// The unchanged routing keeps each rule after every event of the fixed composed sequences, and the
// routing that puts back each finding's old rule breaks its rule there, in the same run.
func TestComposedRoutingKeepsItsRules(t *testing.T) {
	t.Parallel()
	for _, r := range routeRules {
		t.Run(r.name+", against "+string(r.fault), func(t *testing.T) {
			t.Parallel()
			if seed, i, broken := firstBrokenRule(composedTraced("", nil), r.holds); broken {
				t.Fatalf("seed %d, event %d: the routing breaks its rule", seed, i)
			}
			seed, i, broken := firstBrokenRule(composedTraced(r.fault, nil), r.holds)
			if !broken {
				t.Fatalf("the planted fault %q keeps the rule on every fixed sequence, so the rule's check cannot fail", r.fault)
			}
			t.Logf("the planted fault %q breaks the rule first at seed %d, event %d", r.fault, seed, i)
		})
	}
}

// The copy of the routing with no wrong rule answers as StepSessions after every event of the fixed
// composed sequences, so a faulted step differs from StepSessions only through its fault; and each
// wrong rule changes an answer of the fixed sequences, so no fault passes unexercised.
func TestComposedCopyIsTheStepWithoutItsFault(t *testing.T) {
	t.Parallel()
	copied := composedFaultedStep("")
	for _, run := range fixedComposedSequences() {
		s := run.start
		for i, e := range run.events {
			want, wantEffects := daemon.StepSessions(run.limits, s, e)
			got, gotEffects := copied(run.limits, s, e)
			if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(gotEffects, wantEffects) {
				t.Fatalf("seed %d, event %d, %+v: the copy of the routing answers otherwise than StepSessions", run.seed, i, e)
			}
			s = want
		}
	}
	for _, f := range everyComposedFault {
		if _, _, ok := firstComposedChange(composedFaultedStep(f)); !ok {
			t.Errorf("no fixed composed sequence has an event that %q changes", f)
		}
	}
}

// firstComposedChange is the first fixed composed sequence and event at which step answers otherwise
// than StepSessions, given the same state.
func firstComposedChange(step composedStepFunc) (composedRun, int, bool) {
	for _, run := range fixedComposedSequences() {
		s := run.start
		for i, e := range run.events {
			want, wantEffects := daemon.StepSessions(run.limits, s, e)
			got, gotEffects := step(run.limits, s, e)
			if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(gotEffects, wantEffects) {
				return run, i, true
			}
			s = want
		}
	}
	return composedRun{}, 0, false
}
