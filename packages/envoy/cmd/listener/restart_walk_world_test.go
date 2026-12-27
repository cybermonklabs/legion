package main

import (
	"fmt"
	"time"
)

// The world of the restart walk: one session, its consumer on the server, its entry, the machine's
// binding, this listener's calls and one other process. It knows who made each consumer and what
// each call read. The oracle judges from it alone, and the product sees only the calls' answers.

type walkMode string

const (
	walkFixed walkMode = "fixed"
	walkFresh walkMode = "fresh"
)

type walkCaller int

const (
	walkRelay walkCaller = iota
	walkRegistration
	walkRepair
)

// walkPass is the relay and the run of a pass, as a record names them.
type walkPass struct{ relay, run string }

// walkCreate is a create that this listener sent. known says that it learned how the create ended,
// and ends is the begun replacement that the create finishes.
type walkCreate struct {
	by      walkCaller
	name    string
	reading uint64
	pass    *walkPass
	made    *walkConsumer
	known   bool
	ends    *walkBegun
}

// walkConsumer is a consumer that the server held. by is nil where another process made it, and once
// a look found it.
type walkConsumer struct {
	name    string
	created time.Time
	by      *walkCreate
}

type walkStepKind int

const (
	walkFound walkStepKind = iota
	walkNone
	walkTried
	walkBegan
	walkSent
	walkMade
	walkRefused
	walkDisowned
)

// walkStep is one thing that a call read or did. walkNone says whether a replacement was open then,
// and walkTried is a replacement that never began: it lost its reservation, or its delete was not
// made.
type walkStep struct {
	kind     walkStepKind
	consumer *walkConsumer
	create   *walkCreate
	pass     *walkPass
	awaiting bool
	open     bool
	unsure   bool
}

// walkAnswer is what the bus answers one call: its steps, the consumer it ends on, whether the call
// succeeds, and whether that consumer is its own create's (planned) or one it finished (created).
type walkAnswer struct {
	steps    []walkStep
	ends     *walkConsumer
	planned  *walkCreate
	created  bool
	given    bool
	notFound bool
	reading  uint64
}

func (a *walkAnswer) found(c *walkConsumer) {
	a.steps = append(a.steps, walkStep{kind: walkFound, consumer: c})
}
func (a *walkAnswer) none(open bool) {
	a.steps = append(a.steps, walkStep{kind: walkNone, open: open})
}
func (a *walkAnswer) refused(create *walkCreate) {
	create.known = true
	a.steps = append(a.steps, walkStep{kind: walkRefused, create: create})
}

// disowned is a create that got no answer, where a read then showed a consumer that it cannot have
// made.
func (a *walkAnswer) disowned(create *walkCreate) {
	create.known = true
	a.steps = append(a.steps, walkStep{kind: walkDisowned, create: create})
}

type walkEntry string

const (
	walkHere      walkEntry = "here"
	walkElsewhere walkEntry = "elsewhere"
	walkEnded     walkEntry = "ended"
)

// walkOperation is an open operation of the fresh names' record.
type walkOperation struct {
	creates bool
	sent    *walkCreate
	landed  *walkConsumer
}

type walkChange struct {
	entry    walkEntry
	revision uint64
}

type walkWorld struct {
	mode     walkMode
	at       time.Time
	seq      uint64
	names    int
	current  *walkConsumer
	recorded string
	open     *walkOperation
	pending  bool
	adrift   *walkCreate
	undead   *walkConsumer
	entry    walkEntry
	unheard  []walkChange
	bound    bool
	revision uint64
}

// ticks begins the next event. Every time, sequence, mark and revision of an event is its tick, so
// two states whose numbers stand in the same order are one state.
func (w *walkWorld) ticks(tick uint64) {
	w.seq = tick
	w.at = time.Unix(int64(tick), 0).UTC()
}

func newWalkWorld(mode walkMode) *walkWorld {
	w := &walkWorld{mode: mode, entry: walkHere, bound: true}
	w.ticks(walkTick)
	w.revision = w.seq
	w.publish(w.consumer(w.name(), nil))
	return w
}

func (w *walkWorld) relays() bool { return w.bound && w.entry == walkHere }

func (w *walkWorld) name() string {
	if w.mode == walkFixed {
		return "s-walk"
	}
	w.names++
	return fmt.Sprintf("session~%d", w.names)
}

func (w *walkWorld) consumer(name string, by *walkCreate) *walkConsumer {
	w.at = w.at.Add(time.Second)
	made := &walkConsumer{name: name, created: w.at, by: by}
	if by != nil {
		by.made = made
	}
	return made
}

func (w *walkWorld) publish(c *walkConsumer) {
	w.current, w.recorded, w.open, w.adrift, w.undead = c, c.name, nil, nil, nil
}

func (w *walkWorld) writeEntry(entry walkEntry) walkChange {
	w.entry = entry
	w.revision = max(w.revision+1, w.seq)
	return walkChange{entry: entry, revision: w.revision}
}

// walkEnd is how a call's create ends.
type walkEnd string

const (
	endAnswered        walkEnd = "answered"
	endUnconfirmed     walkEnd = "answered, its stream unconfirmed"
	endReadBack        walkEnd = "unanswered, its consumer read back"
	endReadBackOther   walkEnd = "unanswered, another process's equal consumer read back"
	endDisowned        walkEnd = "unanswered, another process's consumer of another start read back"
	endLanded          walkEnd = "landed and unanswered"
	endAbsent          walkEnd = "unanswered and not landed"
	endRefused         walkEnd = "refused"
	endRaced           walkEnd = "refused, another process was first"
	endAnsweredOther   walkEnd = "answered with the consumer that another process made"
	endAbsentAnswered  walkEnd = "not landed, and the next answered"
	endAbsentRefused   walkEnd = "not landed, and the next refused"
	endRecordedOutside walkEnd = "answered, a read outside the lock recorded it first"
	endReadOutside     walkEnd = "unanswered, a read outside the lock recorded it first"
	endAbsentTwice     walkEnd = "not landed, and neither is the next"
	endAbsentLanded    walkEnd = "not landed, and the next landed and unanswered"
	endUnrecorded      walkEnd = "answered, and the write that records it failed"
	endRecordLost      walkEnd = "answered, and the write that records it got no answer"
	endAdopts          walkEnd = "never sent, since another process's create landed first"
	endFinds           walkEnd = "never sent, since another process finished its own create first"
	endOutraced        walkEnd = "never sent, since another process reserved the name first"
	endAtLimit         walkEnd = "refused at the consumer limit, the old consumer deleted"
)

func (w *walkWorld) ends(by walkCaller) []walkEnd {
	ends := w.createEnds(by)
	if w.mode == walkFresh {
		ends = append(ends, endAbsentTwice, endAbsentLanded, endUnrecorded, endRecordLost)
	}
	if w.open != nil && w.open.creates {
		ends = append(ends, endAdopts, endFinds)
	}
	return ends
}

func (w *walkWorld) createEnds(by walkCaller) []walkEnd {
	switch {
	case w.mode == walkFresh && by == walkRelay && w.current != nil:
		return []walkEnd{endAnswered, endUnconfirmed, endReadBack, endLanded, endAbsent, endRefused, endAtLimit, endAbsentAnswered, endAbsentRefused, endRecordedOutside, endReadOutside}
	case w.mode == walkFixed && by == walkRelay:
		return []walkEnd{endAnswered, endUnconfirmed, endLanded, endAbsent, endRefused, endRaced, endAnsweredOther}
	case w.mode == walkFixed && by == walkRepair:
		return []walkEnd{endAnswered, endLanded, endAbsent, endRefused, endRaced, endAnsweredOther}
	case w.mode == walkFixed:
		return []walkEnd{endAnswered, endReadBack, endReadBackOther, endDisowned, endLanded, endAbsent, endRefused, endRaced, endAnsweredOther}
	case by == walkRelay:
		return []walkEnd{endAnswered, endUnconfirmed, endReadBack, endLanded, endAbsent, endRefused, endAbsentAnswered, endAbsentRefused, endRecordedOutside, endReadOutside}
	}
	return []walkEnd{endAnswered, endReadBack, endLanded, endAbsent, endRefused, endAbsentRefused, endRecordedOutside, endReadOutside, endOutraced}
}

type walkCall struct {
	by   walkCaller
	pass *walkPass
}

func (w *walkWorld) send(a *walkAnswer, call walkCall) *walkCreate {
	create := &walkCreate{by: call.by, name: w.name(), reading: w.seq, pass: call.pass}
	a.steps = append(a.steps, walkStep{kind: walkSent, create: create})
	return create
}

// creates plays the create of a call from its plan to the call's answer.
func (w *walkWorld) creates(a *walkAnswer, call walkCall, end walkEnd) {
	switch end {
	case endAbsentAnswered:
		w.send(a, call)
		end = endAnswered
	case endAbsentRefused:
		w.send(a, call)
		end = endRefused
	case endAbsentTwice:
		w.send(a, call)
		end = endAbsent
	case endAbsentLanded:
		w.send(a, call)
		end = endLanded
	case endAdopts:
		w.publish(w.consumer(w.name(), nil))
		a.ends, a.created, a.given = w.current, true, call.by != walkRelay
		return
	case endFinds:
		w.publish(w.consumer(w.name(), nil))
		w.seq++
		a.found(w.current)
		a.ends, a.given, a.reading = w.current, true, w.seq
		return
	}
	create := w.send(a, call)
	creates := w.open != nil && w.open.creates || w.open == nil && w.current == nil
	lands := func() *walkConsumer { return w.consumer(create.name, create) }
	stays := func(landed *walkConsumer) {
		if w.mode == walkFresh {
			w.open = &walkOperation{creates: creates, sent: create, landed: landed}
		}
	}
	made := func(c *walkConsumer) {
		create.known = true
		a.steps = append(a.steps, walkStep{kind: walkMade, consumer: c, create: create})
	}
	switch end {
	case endAnswered, endUnconfirmed:
		c := lands()
		made(c)
		w.publish(c)
		w.pending = false
		a.ends, a.planned, a.created, a.given = c, create, true, end == endAnswered
	case endAnsweredOther:
		c := w.consumer(create.name, nil)
		a.steps = append(a.steps, walkStep{kind: walkMade, consumer: c, create: create})
		w.publish(c)
		w.pending = false
		a.ends, a.planned, a.created, a.given = c, create, true, true
	case endDisowned:
		w.publish(w.consumer(create.name, nil))
		w.pending = false
		a.disowned(create)
		a.ends, a.given = w.current, true
	case endReadBack, endReadBackOther:
		c := w.consumer(create.name, nil)
		if end == endReadBack {
			c.by, create.made = create, c
		}
		w.publish(c)
		w.pending = false
		a.ends, a.created, a.given = c, true, call.by != walkRelay
		if w.mode == walkFixed {
			a.planned = create
		}
	case endRecordedOutside, endReadOutside:
		c := lands()
		if end == endRecordedOutside {
			made(c)
		}
		w.publish(c)
		w.seq++
		a.found(c)
		a.ends, a.given, a.reading = c, true, w.seq
	case endUnrecorded:
		c := lands()
		made(c)
		stays(c)
	case endRecordLost:
		c := lands()
		made(c)
		w.publish(c)
	case endLanded:
		c := lands()
		if w.mode == walkFixed {
			w.publish(c)
		}
		stays(c)
	case endAbsent:
		w.adrift = create
		stays(nil)
	case endRefused, endAtLimit:
		a.refused(create)
		stays(nil)
		if end == endAtLimit {
			w.current = nil
		}
	case endRaced:
		w.publish(w.consumer(create.name, nil))
		a.refused(create)
		if call.by == walkRelay {
			return
		}
		if call.by == walkRepair {
			a.found(w.current)
		}
		w.pending = false
		a.ends, a.given = w.current, true
	}
}

// missesCurrent is the fresh names' read of a consumer that the record names and the server does not
// hold.
func (w *walkWorld) missesCurrent(a *walkAnswer) {
	if w.mode == walkFresh && w.recorded != "" {
		a.none(false)
	}
}

// restarts plays RestartAtFloor. It keeps a consumer with nothing awaiting, and replaces another.
func (w *walkWorld) restarts(pass *walkPass, replaces, awaiting bool, deletes walkDelete, end walkEnd) (a walkAnswer) {
	a.reading = w.seq
	call := walkCall{by: walkRelay, pass: pass}
	switch {
	case w.open != nil && w.open.landed != nil:
		w.publish(w.open.landed)
		a.ends, a.created = w.current, true
		return a
	case w.open != nil:
		if w.open.creates {
			a.none(false)
		}
		w.creates(&a, call, end)
		return a
	case w.current == nil && w.pending:
		a.none(true)
		w.creates(&a, call, end)
		return a
	case w.current == nil:
		a.notFound = true
		w.missesCurrent(&a)
		return a
	}
	a.found(w.current)
	if !replaces {
		w.pending = false
		a.ends, a.given = w.current, true
		return a
	}
	step := walkStep{kind: walkBegan, consumer: w.current, pass: pass, awaiting: awaiting, unsure: deletes == deleteUnreserved}
	if deletes == deleteFails || deletes == deleteOutraced {
		step.kind = walkTried
	}
	a.steps = append(a.steps, step)
	if w.mode == walkFixed {
		w.pending = true
	}
	switch deletes {
	case deleteAdrift:
		w.undead = w.current
		return a
	case deleteFails:
		return a
	case deleteUnreserved:
		w.open = &walkOperation{}
		return a
	case deleteOutraced:
		w.publish(w.consumer(w.name(), nil))
		a.found(w.current)
		a.ends, a.given = w.current, true
		return a
	case deleteUnanswered:
		w.current = nil
		return a
	}
	if w.mode == walkFixed {
		w.current = nil
	}
	w.creates(&a, call, end)
	return a
}

type walkDelete string

const (
	deleteLands      walkDelete = "lands"
	deleteUnanswered walkDelete = "lands and gets no answer"
	deleteAdrift     walkDelete = "gets no answer and has not landed"
	deleteFails      walkDelete = "is not made"
	deleteUnreserved walkDelete = "never comes, since the reservation got no answer"
	deleteOutraced   walkDelete = "never comes, since another process reserved the name first"
)

// ensures plays the consumer call of a registration or a repair. fails is a call that attempts
// nothing: it cannot give the consumer its filter, or cannot read the stream for a start.
func (w *walkWorld) ensures(by walkCaller, fails bool, end walkEnd) (a walkAnswer) {
	a.reading = w.seq
	switch {
	case w.open != nil && w.open.landed != nil:
		w.publish(w.open.landed)
		a.ends, a.created, a.given = w.current, true, !fails
		return a
	case w.open != nil:
		if w.open.creates {
			a.none(false)
		}
	case w.current != nil:
		a.found(w.current)
		w.pending = false
		if !fails {
			a.ends, a.given = w.current, true
		}
		return a
	default:
		a.none(w.pending)
	}
	switch {
	case fails:
	case end == endOutraced:
		w.publish(w.consumer(w.name(), nil))
		a.found(w.current)
		a.ends, a.given = w.current, true
	default:
		w.creates(&a, walkCall{by: by}, end)
	}
	return a
}

// deletes plays this listener's own delete of the consumer of a session that ended.
func (w *walkWorld) deletes(lands bool) (a walkAnswer) {
	if w.open != nil && w.open.landed != nil {
		w.publish(w.open.landed)
	}
	w.open = nil
	if w.current != nil {
		a.found(w.current)
	} else {
		w.missesCurrent(&a)
	}
	w.pending = false
	if a.given = lands; lands {
		w.current, w.recorded, w.adrift, w.undead = nil, "", nil, nil
	}
	return a
}

// keepsListed plays KeepListed on a consumer that a list made earlier held.
func (w *walkWorld) keepsListed(listed *walkConsumer) (a walkAnswer, kept bool) {
	if w.pending || w.open != nil && w.open.landed != nil || w.recorded != listed.name {
		return a, false
	}
	w.open = nil
	return walkAnswer{ends: listed, given: true, reading: w.seq}, true
}
