package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
)

const (
	walkTick    = 10
	walkChoices = 3

	walkAlikeChoices = 2
	walkAlikeOrders  = 4000
)

var walkFloors = map[walkMode]int{walkFixed: 270_500, walkFresh: 386_500}

type walk struct {
	*walkWorld
	o        *walkOracle
	p        *walkProduct
	tick     uint64
	count    int
	runs     []*walkRun
	live     *walkRun
	listed   *walkConsumer
	listedAt uint64
	slow     *walkCreate
	landing  bool
	loses    bool
	gains    bool
}

type walkRun struct {
	pass    *walkPass
	run     *relayRun
	relay   *walkRelayState
	passing *walkPassing
	before  *walkRun
	stopped relayCancelReason
}

type walkPassing struct {
	a      walkAnswer
	steps  []bus.SessionConsumerStep
	at     uint64
	looked bool
}

func newWalk(mode walkMode) (w *walk, wrong []string) {
	w = &walk{walkWorld: newWalkWorld(mode), o: &walkOracle{mode: mode}, tick: walkTick}
	w.p = newWalkProduct(w.walkWorld)
	w.starts(nil)
	for _, do := range []func(*walk) []string{
		func(w *walk) []string {
			return w.calls(func() walkAnswer { return w.restarts(w.live.pass, walkRestart{}) })
		},
		func(w *walk) []string { return w.passLooks(w.live) },
		func(w *walk) []string { return w.passStarts(w.live) },
	} {
		wrong = append(wrong, w.plays(walkEvent{do: do})...)
	}
	return w, wrong
}

func (w *walk) starts(previous *walkRun) {
	w.count++
	id := fmt.Sprintf("run-%d", w.count)
	run := &walkRun{before: previous}
	if previous == nil {
		run.run = w.p.runs(nil, id)
		run.relay = w.o.begins(run.run.relay.id)
	} else {
		run.run = w.p.runs(previous.run, id)
		run.relay = previous.relay
	}
	run.pass = &walkPass{relay: run.relay.id, run: id}
	w.dropsList()
	w.live, w.runs = run, append(slices.Clone(w.runs), run)
}

func (w *walk) stops(cause relayCancelReason) {
	run := w.live
	run.stopped, w.live = cause, nil
	w.p.stops(run.run, cause)
	w.dropsList()
}

func (w *walk) takesOver() []string {
	previous := w.live
	w.stops(relayCancelNewEpoch)
	w.starts(previous)
	return w.replacedExit()
}

func (w *walk) replacedExit() (wrong []string) {
	for i := 0; i < len(w.runs); i++ {
		if run := w.runs[i]; run.stopped == relayCancelNewEpoch && run.passing == nil && run.before == nil {
			wrong = append(wrong, w.exits(run)...)
			i = -1
		}
	}
	return wrong
}

func (w *walk) exits(run *walkRun) []string {
	w.p.exits(run.run, run.stopped)
	w.runs = slices.DeleteFunc(slices.Clone(w.runs), func(r *walkRun) bool { return r == run })
	for _, next := range w.runs {
		if next.before == run {
			next.before = nil
		}
	}
	if run.stopped == relayCancelNewEpoch {
		return w.judges(nil)
	}
	writers := w.o.writers(run.relay)
	w.o.relayEnds(run.relay)
	return w.writes(run.relay, writers)
}

func (w *walk) judges(right [][]walkReason) []string {
	causes, records := w.p.drain()
	wrong := w.o.counted(right, causes)
	if len(records) > 0 {
		wrong = append(wrong, fmt.Sprintf("wrote %+v at no start, no end and no forgetting", records))
	}
	return wrong
}

func (w *walk) writes(relay *walkRelayState, writers []walkWriter) []string {
	causes, records := w.p.drain()
	return append(w.o.counted(nil, causes), w.o.wrote(records, relay, writers)...)
}

func (w *walk) forgets(product func()) []string {
	writers := w.o.writers(nil)
	w.o.forget()
	product()
	return w.writes(nil, writers)
}

func (w *walk) changes(entry walkEntry) walkChange {
	if (entry == walkEnded) != (w.entry == walkEnded) {
		w.o.recordEnds()
	}
	return w.writeEntry(entry)
}

func (w *walk) hears(change walkChange) []string {
	product := func() { w.p.hears(change) }
	switch {
	case change.entry == walkHere, change.order <= w.o.seen:
		product()
		return w.judges(nil)
	case change.entry == walkEnded && w.bound:
		w.o.ended = true
		product()
		return w.judges(nil)
	}
	return w.forgets(product)
}

func (w *walk) looks(a walkAnswer, at uint64, look bool, relay *walkRelayState) (right [][]walkReason) {
	look = look && w.relays()
	finds := func(c *walkConsumer) {
		if reasons := w.o.finds(c, at, relay); reasons != nil {
			right = append(right, reasons)
		}
	}
	if look && w.o.ended {
		if a.readNothing() {
			return nil
		}
		w.o.returns()
	}
	look = look && at >= w.o.lookedAt
	if look {
		w.o.looked, w.o.lookedAt = true, at
	}
	for _, step := range a.steps {
		switch {
		case step.kind != walkFound:
			w.o.learns(step, at, relay)
		case look:
			finds(step.consumer)
		}
	}
	if !look {
		switch {
		case w.o.begun:
		case w.relays():
			w.o.begun, w.o.seen = true, w.order
		default:
			w.o.forget()
		}
		return nil
	}
	if a.ends != nil {
		finds(a.ends)
	}
	if a.notFound {
		w.o.relayFoundNone(at)
	} else if relay != nil && a.ends == nil && a.readNoneLast() {
		w.o.passEndsOnNone(at)
	}
	w.o.begun, w.o.seen = true, w.order
	return right
}

func (w *walk) calls(call func() walkAnswer) []string {
	w.dropsList()
	a := call()
	w.live.passing = &walkPassing{a: a, steps: w.p.steps(a), at: w.tick}
	return w.judges(nil)
}

func (w *walk) dropsList() {
	w.listed = nil
	w.p.dropsList()
}

func (w *walk) startsFirst(unread bool) []string {
	listed, at, called := w.listed, w.listedAt, w.p.called()
	w.dropsList()
	if a, kept := w.keepsListed(listed); kept {
		passing := &walkPassing{a: a, at: at}
		if called {
			if passing.looked = unread || !w.stands(listed); !passing.looked {
				passing.a.ends, passing.at = w.current, w.tick
			}
		}
		w.live.passing = passing
		return w.judges(nil)
	}
	if w.slow != nil || w.open != nil || w.current == nil && (w.pending || w.cut) {
		return w.judges(nil)
	}
	return w.calls(func() walkAnswer { return w.restarts(w.live.pass, walkRestart{}) })
}

func (w *walk) stands(listed *walkConsumer) bool {
	return w.current != nil && w.current.name == listed.name
}

func (w *walk) passLooks(run *walkRun) []string {
	pass := run.passing
	pass.looked = true
	right := w.looks(pass.a, pass.at, run.stopped == relayCancelUnknown || run.stopped == relayCancelNewEpoch, run.relay)
	w.p.looks(run)
	wrong := w.judges(right)
	if !pass.a.given {
		wrong = append(wrong, w.passEnds(run)...)
	}
	return wrong
}

func (w *walk) passStarts(run *walkRun) []string {
	boundary, gap, raised := w.p.starts(run)
	wrong := w.o.starts(run.relay, run.passing.a, *run.pass, boundary, gap, raised)
	wrong = append(wrong, w.writes(run.relay, w.o.writers(run.relay))...)
	return append(wrong, w.passEnds(run)...)
}

func (w *walk) passEnds(run *walkRun) []string {
	run.passing = nil
	return w.replacedExit()
}

func (w *walk) lost() relayCancelReason {
	if w.entry == walkEnded {
		return relayCancelSessionGone
	}
	return relayCancelNotOurs
}

func (w *walk) loopReads() []string {
	if w.live == nil {
		w.starts(nil)
	} else {
		w.stops(w.lost())
	}
	return w.judges(nil)
}

func (w *walk) loopHears(lists bool) []string {
	if w.loses && w.live != nil {
		w.stops(relayCancelTermEnded)
	}
	w.loses, w.gains = false, false
	if !w.relays() {
		return w.judges(nil)
	}
	w.starts(nil)
	if lists {
		w.listed, w.listedAt = w.current, w.tick
		w.p.lists()
	}
	return w.judges(nil)
}

func (w *walk) registers(fails bool, end walkEnd, written bool) []string {
	before := w.entry
	a := w.ensures(walkRegistration, fails, end)
	if !a.given || !written {
		w.looks(a, w.tick, false, nil)
		w.p.registers(a, before, false)
		return w.judges(nil)
	}
	return w.isWritten(a, before, func() { w.p.registers(a, before, true) })
}

func (w *walk) isWritten(a walkAnswer, before walkEntry, product func()) []string {
	w.changes(walkHere)
	if before == walkHere {
		right := w.looks(a, w.tick, true, nil)
		product()
		return w.judges(right)
	}
	writers := w.o.writers(nil)
	w.o.forget()
	right := w.looks(a, w.tick, true, nil)
	product()
	causes, records := w.p.drain()
	return append(w.o.counted(right, causes), w.o.wrote(records, nil, writers)...)
}

func (w *walk) registersSlowly() []string {
	before := w.entry
	a := walkAnswer{reading: w.seq}
	a.none(w.pending)
	w.slow = w.send(&a, walkCall{by: walkRegistration})
	return w.isWritten(a, before, func() { w.p.registers(a, before, true) })
}

func (w *walk) joins() []string {
	before := w.entry
	w.changes(walkHere)
	if before == walkHere {
		w.p.joins(before)
		return w.judges(nil)
	}
	return w.forgets(func() { w.p.joins(before) })
}

func (w *walk) slowEnds(end walkEnd) []string {
	create := w.slow
	a := walkAnswer{reading: create.reading}
	lands := func() *walkConsumer {
		c := w.consumer(create.name, create)
		w.publish(c)
		w.pending = false
		return c
	}
	other := func() *walkConsumer {
		if w.current == nil {
			w.publish(w.consumer(create.name, nil))
		}
		w.pending = false
		return w.current
	}
	switch end {
	case endAnswered:
		create.known = true
		c := lands()
		a.steps = []walkStep{{kind: walkMade, consumer: c, create: create}}
		a.ends, a.planned, a.created, a.given = c, create, true, true
	case endAnsweredOther:
		a.steps = []walkStep{{kind: walkMade, consumer: other(), create: create}}
		a.ends, a.planned, a.created, a.given = w.current, create, true, true
	case endReadBack:
		a.ends, a.planned, a.created, a.given = lands(), create, true, true
	case endReadBackOther:
		a.ends, a.planned, a.created, a.given = other(), create, true, true
	case endDisowned:
		a.disowned(create)
		a.ends, a.given = other(), true
	case endLanded:
		lands()
	case endAbsent:
		w.adrift = append(slices.Clone(w.adrift), create)
	case endRefused:
		a.refused(create)
	case endRaced:
		a.refused(create)
		a.ends, a.given = other(), true
	}
	w.slow, w.landing = nil, w.landing || a.given
	w.looks(a, w.tick, false, nil)
	w.p.slowEnds(a)
	return w.judges(nil)
}

func (w *walk) repairs(fails bool, end walkEnd) []string {
	w.landing = false
	a := w.ensures(walkRepair, fails, end)
	right := w.looks(a, w.tick, true, nil)
	w.p.repairs(a, lookRepair)
	return w.judges(right)
}

func (w *walk) deleteLooks(lands bool, end walkEnd) []string {
	a := w.deletes(lands, end)
	var right [][]walkReason
	if (w.o.ended || w.bound) && w.o.looked {
		for _, step := range a.steps {
			if step.kind != walkFound {
				w.o.learns(step, w.tick, nil)
			} else if reasons := w.o.finds(step.consumer, w.tick, nil); reasons != nil {
				right = append(right, reasons)
			}
		}
	}
	w.p.deletes(a)
	return w.judges(right)
}

func (w *walk) deletesAfterEnd() []string { return w.deletesOvertaken("") }

func (w *walk) deletesOvertaken(end walkEnd) []string {
	return append(w.deleteLooks(true, end), w.forgets(w.p.forgets)...)
}

func (w *walk) deletesAndRepairs(fails bool, end walkEnd) []string {
	wrong := w.deleteLooks(true, "")
	w.unheard = append(slices.Clone(w.unheard), w.changes(walkHere))
	if end != endUnread && w.relays() {
		w.o.ended = false
	}
	a := w.ensures(walkRepair, fails, end)
	right := w.looks(a, w.tick, true, nil)
	w.p.repairs(a, lookRepairAfterDelete)
	return append(wrong, w.judges(right)...)
}

func (w *walk) prunes() []string {
	if w.o.ended {
		return w.forgets(w.p.prunes)
	}
	w.p.prunes()
	return w.judges(nil)
}

type walkEvent struct {
	name   string
	choice bool
	do     func(*walk) []string
}

func (w *walk) plays(event walkEvent) []string {
	w.tick += walkTick
	w.ticks(w.tick)
	w.p.ticks()
	wrong := event.do(w)
	w.o.settles()
	return append(wrong, w.p.disturbs()...)
}

func (w *walk) locked() bool {
	return slices.ContainsFunc(w.runs, func(run *walkRun) bool { return run.passing != nil && !run.passing.looked })
}

func (w *walk) events() (events []walkEvent) {
	add := func(name string, do func(*walk) []string) {
		events = append(events, walkEvent{name: name, choice: true, do: do})
	}
	follows := func(name string, do func(*walk) []string) {
		events = append(events, walkEvent{name: name, do: do})
	}
	creates := w.open != nil && w.open.landed == nil || w.open == nil && w.current == nil
	w.runEvents(add, follows, creates)
	if !w.locked() {
		w.lockedEvents(add, follows, creates)
	}
	if w.slow != nil {
		for _, end := range w.ends(walkRegistration) {
			if w.current == nil || !slices.Contains([]walkEnd{endAnswered, endReadBack, endLanded}, end) {
				add("the slow create ends: "+string(end), func(w *walk) []string { return w.slowEnds(end) })
			}
		}
	}
	add("the timed drop comes", (*walk).prunes)
	w.otherProcess(add)
	w.surroundings(add, follows)
	return events
}

func (w *walk) runEvents(add, follows func(string, func(*walk) []string), creates bool) {
	stopped := 0
	for i, run := range w.runs {
		name := "the pass"
		if run != w.live {
			name = "the stopped run's pass"
			if stopped++; stopped > 1 {
				name = fmt.Sprintf("the pass of stopped run %d", stopped)
			}
		}
		switch {
		case run.passing != nil && !run.passing.looked:
			follows(name+" looks", func(w *walk) []string { return w.passLooks(w.runs[i]) })
		case run.passing != nil:
			follows(name+" starts the relay", func(w *walk) []string { return w.passStarts(w.runs[i]) })
			unsettled := add
			if run.stopped != relayCancelUnknown {
				unsettled = follows
			}
			unsettled(name+" cannot settle the filter, and starts nothing", func(w *walk) []string { return append(w.passEnds(w.runs[i]), w.judges(nil)...) })
		case run.stopped != relayCancelUnknown && run.before == nil:
			follows(strings.TrimSuffix(strings.Replace(name, "pass of ", "", 1), "'s pass")+" ends", func(w *walk) []string { return w.exits(w.runs[i]) })
		}
	}
	if w.live == nil {
		return
	}
	if w.live.passing == nil && w.live.before == nil && w.entry == walkHere && !w.locked() {
		if w.slow == nil {
			w.passEvents(add, creates)
		}
		if w.listed != nil {
			follows("the relay starts first after the gain", func(w *walk) []string { return w.startsFirst(false) })
			if w.p.called() && w.stands(w.listed) {
				follows("the relay starts first after the gain, and cannot read the consumer", func(w *walk) []string { return w.startsFirst(true) })
			}
		}
	}
	if w.live.passing == nil && w.live.before == nil && w.live.relay.untold {
		follows("a frame tells the gap", func(w *walk) []string { w.live.relay.untold = false; w.p.frames(w.live.run); return nil })
	}
	if w.relays() {
		add("a new run takes the relay over", (*walk).takesOver)
	}
}

func (w *walk) lockedEvents(add, follows func(string, func(*walk) []string), creates bool) {
	if w.slow == nil {
		w.registrationEvents(add, creates)
		if w.entry == walkHere {
			w.repairEvents(add, creates, "a repair")
		}
		if w.landing && w.entry == walkHere {
			w.repairEvents(follows, creates, "the slow create lands: its repair")
		}
	} else {
		add("a registration joins the create in flight", (*walk).joins)
	}
	if w.landing && w.entry != walkHere {
		follows("the slow create lands, and the session has no record here", func(w *walk) []string { w.landing = false; return nil })
	}
	if w.entry != walkEnded {
		return
	}
	follows("the delete lands", (*walk).deletesAfterEnd)
	add("the delete fails", func(w *walk) []string { return w.deleteLooks(false, "") })
	if w.mode == walkFresh && w.current != nil {
		add("the delete is reserved and fails", func(w *walk) []string { return w.deleteLooks(false, endReserved) })
	}
	add("the delete cannot read the consumer", func(w *walk) []string { return w.deleteLooks(false, endUnread) })
	if w.mode == walkFresh && w.current != nil {
		for _, end := range []walkEnd{endGone, endReplaced, endMadeAgain} {
			add("the delete reads the consumer, which "+string(end)+", and lands", func(w *walk) []string { return w.deletesOvertaken(end) })
		}
	}
	repair := "the delete lands, another process brings the session back, and the repair"
	add(repair+" fails before its create", func(w *walk) []string { return w.deletesAndRepairs(true, "") })
	add(repair+" cannot read the consumer", func(w *walk) []string { return w.deletesAndRepairs(false, endUnread) })
	for _, end := range w.ends(walkRepair) {
		add(repair+"'s create is "+string(end), func(w *walk) []string { return w.deletesAndRepairs(false, end) })
	}
}

func (w *walk) passEvents(add func(string, func(*walk) []string), creates bool) {
	calls := func(name string, how walkRestart) {
		add("a pass "+name, func(w *walk) []string {
			return w.calls(func() walkAnswer { return w.restarts(w.live.pass, how) })
		})
	}
	calls("cannot read the consumer", walkRestart{end: endUnread})
	if w.mode == walkFixed && creates && !w.pending {
		calls("finds none, and its create is "+string(endRecordUnread), walkRestart{end: endRecordUnread})
	}
	switch {
	case w.open != nil && w.open.landed != nil:
		calls("takes the consumer of the open operation", walkRestart{})
	case (w.open == nil || w.open.deletes) && creates && !w.pending && !w.cut:
		calls("finds none", walkRestart{})
	case creates:
		for _, end := range w.ends(walkRelay) {
			calls("creates, and that is "+string(end), walkRestart{end: end})
		}
		if w.mode == walkFixed && len(w.adrift) > 0 {
			calls("creates, and that is "+string(endRacedLate), walkRestart{end: endRacedLate})
		}
	default:
		calls("keeps the consumer", walkRestart{})
		calls("keeps the consumer, and has its unconfirmed messages put back", walkRestart{awaiting: true})
		calls("replaces a consumer with nothing awaiting", walkRestart{replaces: true, end: endAnswered})
		for _, end := range w.ends(walkRelay) {
			calls("replaces the consumer, and its create is "+string(end), walkRestart{replaces: true, awaiting: true, end: end})
			calls("finds a consumer that "+string(updateGone)+", and its create is "+string(end), walkRestart{updates: updateGone, end: end})
		}
		failures, goneFailures := []walkDelete{deleteFails, deleteUnanswered, deleteAdrift}, []walkDelete{deleteFails}
		if w.mode == walkFresh {
			failures = []walkDelete{deleteOutraced, deleteUnreserved}
			goneFailures = failures
		} else {
			for _, updates := range []walkUpdate{updateMadeAgain, updateGoneMadeAgain} {
				calls("finds a consumer that "+string(updates), walkRestart{updates: updates})
				calls("finds a consumer that "+string(updates)+", and "+string(endFails), walkRestart{updates: updates, end: endFails})
			}
			for _, end := range []walkEnd{endAnswered, endRefused} {
				calls("replaces a consumer that "+string(updateMadeAgain)+", and its create is "+string(end), walkRestart{updates: updateMadeAgain, replaces: true, awaiting: true, end: end})
			}
			calls("replaces a consumer that "+string(updateMadeAgain)+", and its delete "+string(deleteUnanswered), walkRestart{updates: updateMadeAgain, replaces: true, awaiting: true, deletes: deleteUnanswered})
			for _, updates := range []walkUpdate{updateGoneTwice, updateMadeAgainGone} {
				for _, end := range []walkEnd{endAnswered, endRefused} {
					calls("finds a consumer that "+string(updates)+", and its create is "+string(end), walkRestart{updates: updates, end: end})
				}
			}
		}
		for _, deletes := range failures {
			calls("replaces the consumer, and its delete "+string(deletes), walkRestart{replaces: true, awaiting: true, deletes: deletes})
		}
		for _, deletes := range goneFailures {
			calls("finds a consumer that "+string(updateGone)+", and its delete "+string(deletes), walkRestart{updates: updateGone, deletes: deletes})
		}
	}
}

func (w *walk) registrationEvents(add func(string, func(*walk) []string), creates bool) {
	registers := func(name string, fails bool, end walkEnd) {
		add("a registration "+name, func(w *walk) []string { return w.registers(fails, end, true) })
		if !fails {
			add("a registration "+name+", and its entry is not written", func(w *walk) []string { return w.registers(false, end, false) })
		}
	}
	registers("cannot read the consumer", true, endUnread)
	if !creates {
		registers("finds the consumer", false, "")
		registers("finds the consumer, and fails", true, "")
		return
	}
	registers("fails before its create", true, "")
	for _, end := range w.ends(walkRegistration) {
		registers("creates, and that is "+string(end), false, end)
	}
	if w.mode == walkFixed {
		add("a registration answers before its create ends", (*walk).registersSlowly)
	}
}

func (w *walk) repairEvents(add func(string, func(*walk) []string), creates bool, repair string) {
	add(repair+" cannot read the consumer", func(w *walk) []string { return w.repairs(true, endUnread) })
	if !creates {
		add(repair+" finds the consumer", func(w *walk) []string { return w.repairs(false, "") })
		add(repair+" finds the consumer, and fails", func(w *walk) []string { return w.repairs(true, "") })
		return
	}
	add(repair+" fails before its create", func(w *walk) []string { return w.repairs(true, "") })
	for _, end := range w.ends(walkRepair) {
		add(repair+" creates, and that is "+string(end), func(w *walk) []string { return w.repairs(false, end) })
	}
}

func (w *walk) otherProcess(add func(string, func(*walk) []string)) {
	quiet := func(name string, do func(*walk)) {
		add(name, func(w *walk) []string { do(w); return nil })
	}
	makes := func(w *walk) { w.publish(w.consumer(w.name(), nil)) }
	switch {
	case w.open != nil && w.open.deletes:
		quiet("another process finishes the open delete", func(w *walk) { w.finishesDelete(&walkAnswer{}) })
	case w.open != nil:
		quiet("another process finishes the open operation", func(w *walk) {
			if w.open.landed != nil {
				w.publish(w.open.landed)
				return
			}
			makes(w)
		})
		quiet("another process gives the open operation up", func(w *walk) { w.open, w.adrift = nil, nil })
	case w.current == nil:
		quiet("another process makes the consumer", makes)
	default:
		quiet("another process replaces the consumer", makes)
	}
	if w.mode == walkFresh && w.open == nil && w.current != nil {
		quiet("another process reserves the consumer's delete and stops", func(w *walk) { w.open = &walkOperation{deletes: true} })
	}
	if w.mode == walkFresh && w.open == nil {
		quiet("another process begins an operation and stops", func(w *walk) { w.open = &walkOperation{creates: w.current == nil} })
		quiet("another process begins an operation whose create lands, and stops", func(w *walk) {
			w.open = &walkOperation{creates: w.current == nil, landed: w.consumer(w.name(), nil)}
		})
	}
	if w.gaps {
		quiet("the stream holds all that the session has not had", func(w *walk) { w.gaps = false })
	} else {
		quiet("the stream removes what the session has not had", func(w *walk) { w.gaps = true })
	}
	if w.current != nil {
		quiet("the consumer vanishes", func(w *walk) { w.current, w.undead = nil, nil })
		if w.mode == walkFixed {
			quiet("another process deletes the consumer to make it again, and stops", func(w *walk) { w.current, w.undead, w.cut = nil, nil, true })
		}
	}
	for i, create := range w.adrift {
		if w.mode == walkFixed && w.current == nil || w.open != nil && w.open.landed == nil && w.open.sent == create {
			name := "the unanswered create lands late"
			if i > 0 {
				name = fmt.Sprintf("unanswered create %d lands late", i+1)
			}
			quiet(name, func(w *walk) {
				create := w.adrift[i]
				c := w.consumer(create.name, create)
				if w.mode == walkFixed {
					w.publish(c)
					return
				}
				w.open.landed, w.adrift = c, nil
			})
		}
	}
	if w.undead != nil && w.undead == w.current {
		quiet("the unanswered delete lands late", func(w *walk) { w.current, w.undead = nil, nil })
	}
}

func (w *walk) surroundings(add, follows func(string, func(*walk) []string)) {
	for _, move := range []struct {
		name  string
		entry walkEntry
	}{
		{"the session moves away", walkElsewhere},
		{"the session ends", walkEnded},
		{"another process of the machine brings the session back", walkHere},
	} {
		if w.entry != move.entry {
			add(move.name, func(w *walk) []string {
				w.unheard = append(slices.Clone(w.unheard), w.changes(move.entry))
				return nil
			})
		}
	}
	for i := range w.unheard {
		name := "the listener hears of the oldest change"
		if i > 0 {
			name = fmt.Sprintf("the listener hears of change %d first", i+1)
		}
		follows(name, func(w *walk) []string { return w.hearsOf(i) })
	}
	if w.bound {
		add("the binding is lost", func(w *walk) []string { w.bound, w.loses = false, true; return nil })
	} else {
		follows("the binding returns after another holder", func(w *walk) []string {
			w.bound, w.gains = true, true
			return w.forgets(w.p.forgetsAll)
		})
		follows("the binding returns with no other holder", func(w *walk) []string { w.bound, w.gains = true, true; return nil })
	}
	switch {
	case w.loses || w.gains:
		follows("the relay loop hears of the binding", func(w *walk) []string { return w.loopHears(false) })
		if w.relays() && w.current != nil {
			follows("the relay loop hears of the binding, and lists the consumers", func(w *walk) []string { return w.loopHears(true) })
		}
	case w.bound && (w.live != nil) != w.relays():
		follows("the relay loop reads the session", (*walk).loopReads)
	}
}

func (w *walk) hearsOf(i int) []string {
	change := w.unheard[i]
	w.unheard = slices.Delete(slices.Clone(w.unheard), i, i+1)
	return w.hears(change)
}

var closings = []struct {
	name string
	end  walkEntry
	then func(*walk) []string
}{
	{name: "then the session moves away for good", end: walkElsewhere},
	{name: "then the session ends for good, and this listener deletes its consumer", end: walkEnded, then: (*walk).deletesAfterEnd},
	{name: "then the session ends for good, and the timed drop comes", end: walkEnded, then: (*walk).prunes},
	{name: "then the listener stops", end: walkHere, then: func(w *walk) []string {
		if w.live != nil {
			w.stops(relayCancelListenerStopping)
		}
		var wrong []string
		for len(w.runs) > 0 {
			wrong = append(wrong, w.exits(w.runs[0])...)
		}
		return append(wrong, w.forgets(w.p.forgetsAll)...)
	}},
}

func (w *walk) closes(end walkEntry, then func(*walk) []string) (wrong []string) {
	play := func(do func(*walk) []string) { wrong = append(wrong, w.plays(walkEvent{do: do})...) }
	for _, looked := range []bool{false, true} {
		for i := 0; i < len(w.runs); i++ {
			if run := w.runs[i]; run.passing != nil && run.passing.looked == looked {
				if looked {
					play(func(w *walk) []string { return w.passEnds(run) })
				} else {
					play(func(w *walk) []string { return w.passLooks(run) })
				}
				i = -1
			}
		}
	}
	if w.slow != nil {
		play(func(w *walk) []string { return w.slowEnds(endRefused) })
	}
	for len(w.unheard) > 0 {
		play(func(w *walk) []string { return w.hearsOf(0) })
	}
	if !w.bound {
		w.bound, w.gains = true, true
	}
	if w.loses || w.gains {
		play(func(w *walk) []string { return w.loopHears(false) })
	}
	if w.entry != end {
		play(func(w *walk) []string { return w.hears(w.changes(end)) })
	}
	if (w.live != nil) != w.relays() {
		play((*walk).loopReads)
	}
	for i := 0; i < len(w.runs); i++ {
		if run := w.runs[i]; run.stopped != relayCancelUnknown && run.before == nil {
			play(func(w *walk) []string { return w.exits(run) })
			i = -1
		}
	}
	if then != nil {
		play(then)
	}
	if len(w.o.owed) > 0 {
		wrong = append(wrong, fmt.Sprintf("%d counts have no record once the listener forgot the session", len(w.o.owed)))
	}
	if consumer, runs, ran := w.p.remembers(); consumer || runs || ran && end == walkEnded {
		wrong = append(wrong, fmt.Sprintf("the listener still holds the session's consumer (%t), its relay (%t) or its last run (%t)", consumer, runs, ran))
	}
	return wrong
}
