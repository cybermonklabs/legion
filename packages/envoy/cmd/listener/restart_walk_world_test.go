package main

import (
	"fmt"
	"slices"
	"time"
)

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

type walkPass struct{ relay, run string }

type walkCreate struct {
	by      walkCaller
	name    string
	reading uint64
	pass    *walkPass
	made    *walkConsumer
	letGo   bool
	gap     bool
	known   bool
	ends    *walkBegun
}

type walkConsumer struct {
	name    string
	created time.Time
	by      *walkCreate
	ends    *walkBegun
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

type walkStep struct {
	kind     walkStepKind
	consumer *walkConsumer
	create   *walkCreate
	pass     *walkPass
	awaiting bool
	open     bool
	unsure   bool
}

type walkAnswer struct {
	steps    []walkStep
	ends     *walkConsumer
	planned  *walkCreate
	created  bool
	given    bool
	notFound bool
	putsBack bool
	reading  uint64
}

func (a *walkAnswer) found(c *walkConsumer) {
	a.steps = append(a.steps, walkStep{kind: walkFound, consumer: c})
}

func (a *walkAnswer) readNothing() bool { return len(a.steps) == 0 && a.ends == nil && !a.notFound }

func (a *walkAnswer) readNoneLast() bool {
	last := walkFound
	for _, step := range a.steps {
		if step.kind == walkFound || step.kind == walkNone {
			last = step.kind
		}
	}
	return last == walkNone
}

func (a *walkAnswer) none(open bool) {
	a.steps = append(a.steps, walkStep{kind: walkNone, open: open})
}
func (a *walkAnswer) refused(create *walkCreate) {
	create.known = true
	a.steps = append(a.steps, walkStep{kind: walkRefused, create: create})
}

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

type walkOperation struct {
	creates bool
	deletes bool
	sent    *walkCreate
	landed  *walkConsumer
}

type walkChange struct {
	entry walkEntry
	order uint64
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
	cut      bool
	adrift   []*walkCreate
	gaps     bool
	undead   *walkConsumer
	entry    walkEntry
	unheard  []walkChange
	bound    bool
	order    uint64
}

func (w *walkWorld) ticks(tick uint64) {
	w.seq = tick
	w.at = time.Unix(int64(tick), 0).UTC()
}

func newWalkWorld(mode walkMode) *walkWorld {
	w := &walkWorld{mode: mode, entry: walkHere, bound: true, gaps: true}
	w.ticks(walkTick)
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
	w.current, w.recorded, w.open, w.cut, w.adrift, w.undead = c, c.name, nil, false, nil, nil
}

func (w *walkWorld) writeEntry(entry walkEntry) walkChange {
	w.entry = entry
	w.order++
	return walkChange{entry: entry, order: w.order}
}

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
	endLimitAnswered   walkEnd = "refused at the consumer limit, and answered once the old consumer is deleted"
	endLimitAbsent     walkEnd = "refused at the consumer limit, and not landed once the old consumer is deleted"
	endUnread          walkEnd = "never sent, since the read before it failed"
	endRecordUnread    walkEnd = "never sent, since the read of the resume record failed"
	endRacedLate       walkEnd = "refused, an earlier create with no answer landed first"
	endReserved        walkEnd = "stays reserved"
	endGone            walkEnd = "goes before its next read"
	endFails           walkEnd = "fails once it found that one"
	endReplaced        walkEnd = "another process replaces before its next read"
	endMadeAgain       walkEnd = "goes before its next read, as another process makes one before the read after it"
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
		return []walkEnd{endAnswered, endUnconfirmed, endReadBack, endLanded, endAbsent, endRefused, endAtLimit, endLimitAnswered, endLimitAbsent, endAbsentAnswered, endAbsentRefused, endRecordedOutside, endReadOutside}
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
	create := &walkCreate{by: call.by, name: w.name(), reading: w.seq, pass: call.pass, gap: call.by == walkRelay && w.gaps}
	a.steps = append(a.steps, walkStep{kind: walkSent, create: create})
	return create
}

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
	case endLimitAnswered, endLimitAbsent:
		a.refused(w.send(a, call))
		w.current = nil
		if end == endLimitAnswered {
			end = endAnswered
		} else {
			end = endAbsent
		}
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
		w.adrift = append(slices.Clone(w.adrift), create)
		stays(nil)
	case endRefused, endAtLimit:
		a.refused(create)
		stays(nil)
		if end == endAtLimit {
			w.current = nil
		}
	case endRaced, endRacedLate:
		c := w.consumer(create.name, nil)
		if end == endRacedLate {
			c = w.consumer(create.name, w.adrift[0])
		}
		w.publish(c)
		a.refused(create)
		if call.by == walkRelay {
			w.seq++
			a.reading = w.seq
		}
		if call.by != walkRegistration {
			a.found(w.current)
		}
		w.pending = false
		a.ends, a.given = w.current, true
	}
}

func (w *walkWorld) missesCurrent(a *walkAnswer) {
	if w.mode == walkFresh && w.recorded != "" {
		a.none(false)
	}
}

type walkRestart struct {
	replaces bool
	awaiting bool
	updates  walkUpdate
	deletes  walkDelete
	end      walkEnd
}

type walkUpdate string

const (
	updateGone          walkUpdate = "is gone at an update"
	updateMadeAgain     walkUpdate = "is another process's new one at an update"
	updateGoneMadeAgain walkUpdate = "is gone at an update and, once another process wrote the resume record first, that one's new one"
	updateMadeAgainGone walkUpdate = "is another process's new one at an update, and that one is gone at the next"
	updateGoneTwice     walkUpdate = "is gone at an update, and so is the new one of another process that wrote the resume record first"
)

func (w *walkWorld) recreatesGone(a *walkAnswer, call walkCall, deletes walkDelete, end walkEnd) {
	gone := w.current
	w.undead = nil
	if deletes == deleteOutraced {
		w.publish(w.consumer(w.name(), nil))
		a.found(w.current)
		a.ends, a.given = w.current, true
		return
	}
	a.none(w.pending)
	if w.mode == walkFixed {
		w.pending, w.current = true, nil
	}
	switch deletes {
	case deleteUnreserved:
		w.open = &walkOperation{}
	case deleteLands:
		w.creates(a, call, end)
	}
	if w.current == gone {
		w.current = nil
	}
}

func (w *walkWorld) restarts(pass *walkPass, how walkRestart) (a walkAnswer) {
	replaces, awaiting, deletes, end := how.replaces, how.awaiting, how.deletes, how.end
	a.reading = w.seq
	call := walkCall{by: walkRelay, pass: pass}
	if end != endUnread {
		w.finishesDelete(&a)
	}
	switch {
	case end == endUnread:
		return a
	case w.open != nil && w.open.landed != nil:
		w.publish(w.open.landed)
		a.found(w.current)
		a.ends, a.created = w.current, true
		return a
	case w.open != nil:
		if w.open.creates {
			a.none(false)
		}
		w.creates(&a, call, end)
		return a
	case end == endRecordUnread:
		a.none(false)
		return a
	case w.current == nil && (w.pending || w.cut):
		a.none(w.pending)
		w.creates(&a, call, end)
		return a
	case w.current == nil:
		a.notFound = true
		w.missesCurrent(&a)
		return a
	}
	a.found(w.current)
	switch how.updates {
	case updateGoneTwice, updateMadeAgainGone:
		if how.updates == updateGoneTwice {
			a.none(w.pending)
			w.pending = true
		}
		w.publish(w.consumer(w.current.name, nil))
		a.found(w.current)
		w.recreatesGone(&a, call, deletes, end)
		return a
	case updateGone:
		w.recreatesGone(&a, call, deletes, end)
		return a
	case updateMadeAgain, updateGoneMadeAgain:
		if how.updates == updateGoneMadeAgain {
			a.none(w.pending)
		}
		w.publish(w.consumer(w.current.name, nil))
		a.found(w.current)
		if end == endFails {
			w.pending = w.pending || how.updates == updateGoneMadeAgain
			return a
		}
	}
	if !replaces {
		w.pending = false
		a.ends, a.given, a.putsBack = w.current, true, awaiting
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
	deleteLands      walkDelete = ""
	deleteUnanswered walkDelete = "lands and gets no answer"
	deleteAdrift     walkDelete = "gets no answer and has not landed"
	deleteFails      walkDelete = "is not made"
	deleteUnreserved walkDelete = "never comes, since the reservation got no answer"
	deleteOutraced   walkDelete = "never comes, since another process reserved the name first"
)

func (w *walkWorld) finishesDelete(a *walkAnswer) {
	if w.open == nil || !w.open.deletes {
		return
	}
	if w.current == nil {
		a.none(false)
	}
	w.current, w.recorded, w.open, w.adrift = nil, "", nil, nil
}

func (w *walkWorld) ensures(by walkCaller, fails bool, end walkEnd) (a walkAnswer) {
	a.reading = w.seq
	if end != endUnread {
		w.finishesDelete(&a)
	}
	switch {
	case end == endUnread:
		return a
	case w.open != nil && w.open.landed != nil:
		w.publish(w.open.landed)
		a.found(w.current)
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

func (w *walkWorld) deletes(lands bool, end walkEnd) (a walkAnswer) {
	if end == endUnread {
		return a
	}
	if w.open != nil && w.open.landed != nil {
		w.publish(w.open.landed)
	}
	w.open = nil
	if w.current != nil {
		a.found(w.current)
	} else {
		w.missesCurrent(&a)
	}
	if end == endGone || end == endMadeAgain {
		a.none(false)
		w.current = nil
	}
	if end == endReplaced || end == endMadeAgain {
		w.publish(w.consumer(w.name(), nil))
		a.found(w.current)
	}
	w.pending, w.cut = false, false
	if a.given = lands; lands {
		w.current, w.recorded, w.adrift, w.undead = nil, "", nil, nil
	}
	if end == endReserved {
		w.open = &walkOperation{deletes: true}
	}
	return a
}

func (w *walkWorld) keepsListed(listed *walkConsumer) (a walkAnswer, kept bool) {
	w.finishesDelete(&a)
	if w.pending || w.open != nil && w.open.landed != nil || w.recorded != listed.name {
		return a, false
	}
	w.open = nil
	return walkAnswer{ends: listed, given: true, reading: w.seq}, true
}
