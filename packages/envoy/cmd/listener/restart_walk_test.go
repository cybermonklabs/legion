package main

import (
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
)

const (
	walkTick    = 10
	walkChoices = 4

	walkOpenCreates = 2
	walkOwed        = 2
	walkUnheard     = 2
)

// walk is one state: the world, what is right by the words, and the listener's own code beside them.
type walk struct {
	*walkWorld
	o        *walkOracle
	p        *walkProduct
	tick     uint64
	count    int
	run      *walkPass
	passing  *walkPassing
	listed   *walkConsumer
	listedAt uint64
	slow     *walkSlowCreate
}

// walkPassing is a pass between its call and its start. It holds the session's lock until its look.
type walkPassing struct {
	pass   *walkPass
	run    *relayRun
	a      walkAnswer
	steps  []bus.SessionConsumerStep
	at     uint64
	told   bool
	looked bool
}

type walkSlowCreate struct {
	create *walkCreate
	ended  bool
	a      walkAnswer
}

// newWalk is a relay that has started on its session's consumer.
func newWalk(mode walkMode) *walk {
	w := &walk{walkWorld: newWalkWorld(mode), o: &walkOracle{mode: mode}, tick: walkTick}
	w.p = newWalkProduct(w.walkWorld)
	w.takesSession()
	for _, do := range []func(*walk) []string{
		func(w *walk) []string {
			return w.calls(func() walkAnswer { return w.restarts(w.run, false, false, deleteLands, "") })
		},
		(*walk).passLooks,
		(*walk).passStarts,
	} {
		if wrong := w.plays(walkEvent{do: do}); len(wrong) > 0 {
			panic(fmt.Sprint("the walk's first pass went wrong: ", wrong))
		}
	}
	return w
}

// takesSession is a new run of the relay loop for the session: of a new relay where none is live.
func (w *walk) takesSession() {
	w.count++
	id := fmt.Sprintf("run-%d", w.count)
	fresh := w.run == nil
	w.p.runs(id)
	w.run = &walkPass{relay: w.p.relayID(), run: id}
	if fresh {
		w.o.begins(w.run.relay)
	}
}

func (w *walk) relayEnds(cause relayCancelReason) []string {
	w.p.exits(cause)
	w.run = nil
	w.dropsList()
	return w.forgets(w.o.relayEnds())
}

// forgets compares the records that the listener writes as it forgets the session. A live relay
// writes those of its own looks as it ends.
func (w *walk) forgets(writer walkWriter) []string {
	_, records := w.p.drain()
	return w.o.wrote(records, writer, w.o.relay == nil)
}

// judges compares what one event counted and wrote. A nil writer is an event that writes nothing.
func (w *walk) judges(right [][]walkReason, writer *walkWriter) (wrong []string) {
	causes, records := w.p.drain()
	wrong = w.o.counted(right, causes)
	if writer == nil {
		return append(wrong, w.o.wrote(records, walkWriter{}, false)...)
	}
	return append(wrong, w.o.wrote(records, *writer, true)...)
}

// changes writes the session's entry and, where the listener hears it, tells the product.
func (w *walk) changes(entry walkEntry, heard bool) []string {
	change := w.writeEntry(entry)
	if !heard {
		w.unheard = append(w.unheard, change)
		return nil
	}
	return w.hears(change)
}

func (w *walk) hears(change walkChange) []string {
	w.p.hears(change)
	switch {
	case change.entry == walkHere, w.relays() && change.revision < w.o.recordAt:
		return nil
	case change.entry == walkEnded && w.bound:
		if w.o.last == nil && !w.o.none {
			w.o.outlives(w.o.writer())
			w.o.gone = true
			return nil
		}
		w.o.ended = true
		return nil
	case change.entry == walkEnded:
		w.o.ended = true
	}
	writer := w.o.writer()
	w.o.forget()
	return w.forgets(writer)
}

// looks takes an answer into the oracle at the moment at: what the call learned, and, where it is a
// look, each consumer that it read and the one that it ends on. A call on a session that this
// listener does not relay is no look.
func (w *walk) looks(a walkAnswer, at uint64, look bool) (right [][]walkReason) {
	look = look && w.relays()
	finds := func(c *walkConsumer) {
		if reasons := w.o.finds(c, at); reasons != nil {
			right = append(right, reasons)
		}
	}
	if look && w.o.ended {
		w.o.returns()
	}
	look = look && at >= w.o.lookedAt
	if look {
		w.o.looked, w.o.gone, w.o.lookedAt = true, false, at
	}
	for _, step := range a.steps {
		switch {
		case step.kind != walkFound:
			w.o.learns(step, at)
		case look:
			finds(step.consumer)
		}
	}
	if !look {
		return nil
	}
	if a.ends != nil {
		finds(a.ends)
	}
	if a.notFound {
		w.o.relayFoundNone(at)
	}
	w.o.recordAt = w.revision
	return right
}

// A pass is three events, since the session and its consumer can change between them.

func (w *walk) calls(call func() walkAnswer) []string {
	w.dropsList()
	a := call()
	w.passing = &walkPassing{pass: w.run, run: w.p.run, a: a, steps: w.p.steps(a), at: w.tick}
	return nil
}

func (w *walk) dropsList() {
	w.listed = nil
	w.p.dropsList()
}

// startsFirst is a run's first start after the binding's gain listed the consumers. Where the list
// is no longer true, it is a pass that reads the consumer again.
func (w *walk) startsFirst() []string {
	if w.p.listIsTrue() {
		return w.callsList()
	}
	w.dropsList()
	if w.open != nil || w.current == nil && w.pending {
		return nil
	}
	return w.calls(func() walkAnswer { return w.restarts(w.run, false, false, deleteLands, "") })
}

func (w *walk) callsList() []string {
	listed, at := w.listed, w.listedAt
	a, kept := w.keepsListed(listed)
	w.dropsList()
	if !kept {
		return nil
	}
	w.passing = &walkPassing{pass: w.run, run: w.p.run, a: a, at: at}
	return nil
}

func (w *walk) passLooks() []string {
	pass := w.passing
	pass.looked = true
	right := w.looks(pass.a, pass.at, !pass.told)
	w.p.looks(pass)
	wrong := w.judges(right, nil)
	if !pass.a.given || pass.told {
		wrong = append(wrong, w.passEnds()...)
	}
	return wrong
}

func (w *walk) passStarts() []string {
	pass := w.passing
	boundary, gap := w.p.starts(pass)
	wrong := w.o.starts(pass.a, *pass.pass, boundary, gap)
	writer := w.o.writer()
	wrong = append(wrong, w.judges(nil, &writer)...)
	return append(wrong, w.passEnds()...)
}

// passEnds ends the relay where the relay was told, during the pass, that the session is not its own.
func (w *walk) passEnds() []string {
	told := w.passing.told
	w.passing = nil
	if !told {
		return nil
	}
	return w.relayEnds(w.lost())
}

func (w *walk) lost() relayCancelReason {
	switch {
	case !w.bound:
		return relayCancelBindingLost
	case w.entry == walkEnded:
		return relayCancelSessionGone
	}
	return relayCancelNotOurs
}

// loopReads is the relay loop reading the session: it ends a relay whose session is not its own,
// at once or once the pass in hand returns, and starts one where the session has none.
func (w *walk) loopReads() []string {
	switch {
	case w.run == nil:
		w.takesSession()
		return nil
	case w.passing != nil:
		w.passing.told = true
		return nil
	}
	return w.relayEnds(w.lost())
}

func (w *walk) registers(fails bool, end walkEnd, written bool) []string {
	before := w.entry
	a := w.ensures(walkRegistration, fails, end)
	if !a.given || !written {
		w.looks(a, w.tick, false)
		w.p.registers(a, before, false)
		return w.judges(nil, nil)
	}
	return w.isWritten(a, before, func() { w.p.registers(a, before, true) })
}

// isWritten is the write of the session's entry and the look that follows it. A registration whose
// write replaced another listener's record, or none, makes the listener forget first.
func (w *walk) isWritten(a walkAnswer, before walkEntry, product func()) []string {
	w.writeEntry(walkHere)
	if before == walkHere {
		right := w.looks(a, w.tick, true)
		product()
		return w.judges(right, nil)
	}
	owed, writer := w.o.owed, w.o.writer()
	w.o.owed = nil
	w.o.forget()
	right := w.looks(a, w.tick, true)
	product()
	causes, records := w.p.drain()
	wrong := w.o.counted(right, causes)
	w.o.owed = owed
	return append(wrong, w.o.wrote(records, writer, w.o.relay == nil)...)
}

func (w *walk) registersSlowly() []string {
	before := w.entry
	a := walkAnswer{reading: w.seq}
	a.none(w.pending)
	create := w.send(&a, walkCall{by: walkRegistration})
	w.slow = &walkSlowCreate{create: create}
	return w.isWritten(a, before, func() { w.p.registersSlowly(a, create, before) })
}

func (w *walk) slowEnds(end walkEnd) []string {
	create := w.slow.create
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
		w.adrift = create
	case endRefused:
		a.refused(create)
	case endRaced:
		a.refused(create)
		a.ends, a.given = other(), true
	}
	w.slow.ended, w.slow.a = true, a
	w.p.slowEnds(a)
	return nil
}

// lands is the landing of a slow create. It is no look: the listener learned how the create ended,
// and the repair that follows it reads the consumer.
func (w *walk) lands(end walkEnd) []string {
	a := w.slow.a
	w.slow = nil
	w.looks(a, w.tick, false)
	if !a.given || w.entry != walkHere {
		return w.judges(nil, nil)
	}
	return w.repairs(false, end)
}

func (w *walk) repairs(fails bool, end walkEnd) []string {
	a := w.ensures(walkRepair, fails, end)
	right := w.looks(a, w.tick, true)
	w.p.repairs(a, lookRepair)
	return w.judges(right, nil)
}

// deleteLooks is this listener's delete, a look only where it looked at the session before: a
// listener also deletes the consumers of other listeners' sessions, and the record that named the
// session's machine is gone.
func (w *walk) deleteLooks(lands bool) []string {
	a := w.deletes(lands)
	var right [][]walkReason
	if (w.o.ended || w.bound) && w.o.looked {
		for _, step := range a.steps {
			if step.kind != walkFound {
				w.o.learns(step, w.tick)
			} else if reasons := w.o.finds(step.consumer, w.tick); reasons != nil {
				right = append(right, reasons)
			}
		}
	}
	w.p.deletes(a)
	return w.judges(right, nil)
}

// deletesAfterEnd is this listener's delete once the session's record ended. The repair that
// follows it finds no record, so the listener forgets.
func (w *walk) deletesAfterEnd(lands bool) []string {
	wrong := w.deleteLooks(lands)
	if !lands {
		return wrong
	}
	writer := w.o.writer()
	w.o.ended = true
	w.o.forget()
	w.p.forgets()
	return append(wrong, w.forgets(writer)...)
}

// deletesAndRepairs is that delete where another process brings the session back before the repair,
// and the repair makes the consumer.
func (w *walk) deletesAndRepairs(end walkEnd) []string {
	wrong := w.deleteLooks(true)
	wrong = append(wrong, w.changes(walkHere, true)...)
	w.o.ended = !w.relays() && w.o.ended
	a := w.ensures(walkRepair, false, end)
	right := w.looks(a, w.tick, true)
	w.p.repairs(a, lookRepairAfterDelete)
	return append(wrong, w.judges(right, nil)...)
}

func (w *walk) prunes() []string {
	writer := w.o.writer()
	w.o.ended = true
	w.o.forget()
	w.p.prunes()
	return w.forgets(writer)
}

func (w *walk) gains(lists bool) {
	w.bound = true
	if !w.relays() {
		return
	}
	w.takesSession()
	if lists {
		w.listed, w.listedAt = w.current, w.tick
		w.p.lists()
	}
}

// walkEvent is one thing that can happen. A choice is a call, a fault, a move or an act of another
// process. Any other event only follows from one that came before, such as a pass's look.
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
	return wrong
}

// events lists what can happen next, by the world alone.
func (w *walk) events() (events []walkEvent) {
	add := func(name string, do func(*walk) []string) {
		events = append(events, walkEvent{name: name, choice: true, do: do})
	}
	follows := func(name string, do func(*walk) []string) {
		events = append(events, walkEvent{name: name, do: do})
	}
	locked := w.passing != nil && !w.passing.looked
	flight := w.slow != nil && !w.slow.ended
	creates := w.open != nil && w.open.landed == nil || w.open == nil && w.current == nil

	if w.passing != nil {
		if locked {
			follows("the pass looks", (*walk).passLooks)
		} else {
			follows("the pass starts the relay", (*walk).passStarts)
			add("the pass cannot settle the filter, and starts nothing", (*walk).passEnds)
		}
	}
	if w.run != nil && w.relays() && !flight && w.passing == nil {
		w.passEvents(add, creates)
		if w.listed != nil {
			follows("the relay starts first after the gain", (*walk).startsFirst)
		}
	}
	if w.run != nil && w.relays() && (w.passing == nil || w.passing.run == w.p.run) {
		add("a new run takes the relay over", func(w *walk) []string { w.takesSession(); return nil })
	}
	if !locked && !flight {
		w.registrationEvents(add, creates)
		if w.relays() {
			w.repairEvents(add, creates)
		}
		if w.entry == walkEnded {
			follows("the delete lands", func(w *walk) []string { return w.deletesAfterEnd(true) })
			add("the delete fails", func(w *walk) []string { return w.deletesAfterEnd(false) })
			if w.o.ended {
				add("the timed drop comes", (*walk).prunes)
			}
			for _, end := range w.ends(walkRepair) {
				add("the delete lands, another process brings the session back, and the repair's create is "+string(end), func(w *walk) []string { return w.deletesAndRepairs(end) })
			}
		}
	}
	if flight {
		for _, end := range w.ends(walkRegistration) {
			if w.current == nil || !slices.Contains([]walkEnd{endAnswered, endReadBack, endLanded, endAbsent}, end) {
				add("the slow create ends: "+string(end), func(w *walk) []string { return w.slowEnds(end) })
			}
		}
	}
	if w.slow != nil && w.slow.ended && !locked {
		if !creates || !w.slow.a.given || w.entry != walkHere {
			follows("the slow create lands", func(w *walk) []string { return w.lands("") })
		} else {
			for _, end := range w.ends(walkRepair) {
				follows("the slow create lands, and the repair's create is "+string(end), func(w *walk) []string { return w.lands(end) })
			}
		}
	}
	if w.o.relay != nil && w.o.relay.untold && w.passing == nil {
		follows("a frame tells the gap", func(w *walk) []string { w.o.relay.untold = false; w.p.frames(); return nil })
	}
	w.otherProcess(add)
	w.surroundings(add, follows)
	return events
}

func (w *walk) passEvents(add func(string, func(*walk) []string), creates bool) {
	calls := func(name string, replaces, awaiting bool, deletes walkDelete, end walkEnd) {
		add("a pass "+name, func(w *walk) []string {
			return w.calls(func() walkAnswer { return w.restarts(w.run, replaces, awaiting, deletes, end) })
		})
	}
	switch {
	case w.open != nil && w.open.landed != nil:
		calls("takes the consumer of the open operation", false, true, deleteLands, "")
	case w.open == nil && creates && !w.pending:
		calls("finds none", false, true, deleteLands, "")
	case creates:
		for _, end := range w.ends(walkRelay) {
			calls("creates, and that is "+string(end), true, true, deleteLands, end)
		}
	default:
		calls("keeps the consumer", false, true, deleteLands, "")
		calls("replaces a consumer with nothing awaiting", true, false, deleteLands, endAnswered)
		for _, end := range w.ends(walkRelay) {
			calls("replaces the consumer, and its create is "+string(end), true, true, deleteLands, end)
		}
		failures := []walkDelete{deleteFails, deleteUnanswered, deleteAdrift}
		if w.mode == walkFresh {
			failures = []walkDelete{deleteOutraced, deleteUnreserved}
		}
		for _, deletes := range failures {
			calls("replaces the consumer, and its delete "+string(deletes), true, true, deletes, "")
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
	if !creates {
		registers("finds the consumer", false, "")
		registers("finds the consumer, and fails", true, "")
		return
	}
	registers("fails before its create", true, "")
	for _, end := range w.ends(walkRegistration) {
		registers("creates, and that is "+string(end), false, end)
	}
	if w.mode == walkFixed && w.slow == nil {
		add("a registration answers before its create ends", (*walk).registersSlowly)
	}
}

func (w *walk) repairEvents(add func(string, func(*walk) []string), creates bool) {
	if !creates {
		add("a repair finds the consumer", func(w *walk) []string { return w.repairs(false, "") })
		add("a repair finds the consumer, and fails", func(w *walk) []string { return w.repairs(true, "") })
		return
	}
	add("a repair fails before its create", func(w *walk) []string { return w.repairs(true, "") })
	for _, end := range w.ends(walkRepair) {
		add("a repair creates, and that is "+string(end), func(w *walk) []string { return w.repairs(false, end) })
	}
}

func (w *walk) otherProcess(add func(string, func(*walk) []string)) {
	quiet := func(name string, do func(*walk)) {
		add(name, func(w *walk) []string { do(w); return nil })
	}
	makes := func(w *walk) { w.publish(w.consumer(w.name(), nil)) }
	switch {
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
	if w.mode == walkFresh && w.open == nil {
		quiet("another process begins an operation and stops", func(w *walk) { w.open = &walkOperation{creates: w.current == nil} })
		quiet("another process begins an operation whose create lands, and stops", func(w *walk) {
			w.open = &walkOperation{creates: w.current == nil, landed: w.consumer(w.name(), nil)}
		})
	}
	if w.current != nil {
		quiet("the consumer vanishes", func(w *walk) { w.current, w.undead = nil, nil })
	}
	if w.adrift != nil && (w.mode == walkFixed && w.current == nil || w.open != nil && w.open.landed == nil && w.open.sent == w.adrift) {
		quiet("the unanswered create lands late", func(w *walk) {
			create := w.adrift
			c := w.consumer(create.name, create)
			if w.mode == walkFixed {
				w.publish(c)
				return
			}
			w.open.landed, w.adrift = c, nil
		})
	}
	if w.undead != nil && w.undead == w.current {
		quiet("the unanswered delete lands late", func(w *walk) { w.current, w.undead = nil, nil })
	}
}

func (w *walk) surroundings(add, follows func(string, func(*walk) []string)) {
	moves := func(name string, entry walkEntry) {
		if w.entry == entry {
			return
		}
		if len(w.unheard) < walkUnheard {
			add(name, func(w *walk) []string { return w.changes(entry, false) })
		}
	}
	moves("the session moves away", walkElsewhere)
	moves("the session ends", walkEnded)
	moves("another process of the machine brings the session back", walkHere)
	if len(w.unheard) > 0 {
		follows("the listener hears of the oldest change", func(w *walk) []string {
			change := w.unheard[0]
			w.unheard = slices.Clone(w.unheard[1:])
			return w.hears(change)
		})
	}
	if w.entry == walkHere {
		add("the session bucket is made again without the session", func(w *walk) []string {
			w.writeEntry(walkEnded)
			return w.hears(walkChange{entry: walkEnded})
		})
	}
	switch {
	case w.bound:
		add("the binding is lost", func(w *walk) []string {
			w.bound = false
			switch {
			case w.passing != nil:
				w.passing.told = true
			case w.run != nil:
				return w.relayEnds(relayCancelBindingLost)
			}
			return nil
		})
	case w.passing == nil:
		for _, lists := range []bool{false, true} {
			name := ""
			if lists {
				name = ", and the consumers are listed"
			}
			if lists && (w.current == nil || w.entry != walkHere) {
				continue
			}
			follows("the binding returns after another holder"+name, func(w *walk) []string {
				writer := w.o.writer()
				w.o.forget()
				w.p.forgetsAll()
				wrong := w.forgets(writer)
				w.gains(lists)
				return wrong
			})
			follows("the binding returns with no other holder"+name, func(w *walk) []string { w.gains(lists); return nil })
		}
	}
	if w.bound && (w.run != nil) != w.relays() && (w.passing == nil || !w.passing.told) {
		follows("the relay loop reads the session", (*walk).loopReads)
	}
}

// within says that the state is inside the caps of the search.
func (w *walk) within() bool {
	open := 0
	for _, sent := range w.o.sent {
		if !sent.create.known {
			open++
		}
	}
	return open <= walkOpenCreates && len(w.o.owed) <= walkOwed && (w.o.relay == nil || len(w.o.relay.open) <= walkOpenCreates)
}

// closings end an order in each way that makes the listener forget the session.
var closings = []struct {
	name string
	end  walkEntry
	then func(*walk) []string
}{
	{name: "then the session moves away for good", end: walkElsewhere},
	{name: "then the session ends for good, and this listener deletes its consumer", end: walkEnded, then: func(w *walk) []string { return w.deletesAfterEnd(true) }},
	{name: "then the session ends for good, and the timed drop comes", end: walkEnded, then: (*walk).prunes},
}

func (w *walk) closes(end walkEntry, then func(*walk) []string) (wrong []string) {
	play := func(do func(*walk) []string) { wrong = append(wrong, w.plays(walkEvent{do: do})...) }
	if w.passing != nil && !w.passing.looked {
		play((*walk).passLooks)
	}
	if w.passing != nil {
		play((*walk).passEnds)
	}
	if w.slow != nil && !w.slow.ended {
		play(func(w *walk) []string { return w.slowEnds(endRefused) })
	}
	if w.slow != nil {
		play(func(w *walk) []string { return w.lands("") })
	}
	for len(w.unheard) > 0 {
		play(func(w *walk) []string {
			change := w.unheard[0]
			w.unheard = slices.Clone(w.unheard[1:])
			return w.hears(change)
		})
	}
	if !w.bound {
		play(func(w *walk) []string { w.gains(false); return nil })
	}
	if w.entry != end {
		play(func(w *walk) []string { return w.changes(end, true) })
	}
	if w.run != nil {
		play((*walk).loopReads)
	}
	if then != nil {
		play(then)
	}
	if len(w.o.owed) > 0 {
		wrong = append(wrong, fmt.Sprintf("%d counts have no record once the listener forgot the session", len(w.o.owed)))
	}
	if consumer, ran := w.p.remembers(); consumer || ran && end == walkEnded {
		wrong = append(wrong, fmt.Sprintf("the listener still holds the session's consumer (%t) or its last run (%t)", consumer, ran))
	}
	return wrong
}
