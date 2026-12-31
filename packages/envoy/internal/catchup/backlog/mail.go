package backlog

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"sort"
	"time"
)

// Mail decides reading, missing-copy lookups and pages without owning a clock or storage.
// Its caller serializes all operations. Answer and alert callbacks run synchronously.
type Mail[T Copy] struct {
	position[T]
	mailbox       string
	most, held    int
	sessions      map[int]*session[T]
	served        map[int]time.Time
	servedCleaned time.Time
	due, pages    sessionDue[T]
	asking        []*session[T]
	answering     int
	alert         func(sid, what string)
	retry         func() time.Duration
}

// New returns a reader that requests no range while it holds most copies; a zero most sets no limit.
// A range never adds more copies than that limit leaves room for, so only leader lookups exceed it:
// each completed lookup can add one copy above it. The caller supplies retry delays and handles alerts.
func New[T Copy](most int, ahead, within uint64, retry func() time.Duration, alert func(sid, what string)) *Mail[T] {
	return &Mail[T]{position: position[T]{ahead: ahead, within: within}, most: most, sessions: map[int]*session[T]{}, served: map[int]time.Time{}, pages: sessionDue[T]{page: true}, retry: retry, alert: alert}
}

type session[T Copy] struct {
	sid              string
	session          int
	came             time.Time
	after, newest    uint64
	rowed            int64
	ready            []heldCopy[T]
	missing          []uint64
	blind, distrusts bool
	whole            bool
	taken            bool
	aside            []heldCopy[T]
	beside           []uint64
	passed           []uint64
	listed, unseen   []uint64
	damaged          []uint64
	unreadable       []uint64
	dependency       uint64
	near, rides      bool
	asks             uint64
	askAt, heard     time.Time
	tries            int
	unheard, read    bool
	wrong            uint64
	shown            int
	told             bool
	page             []heldCopy[T]
	pageAt           time.Time
	hears            []uint64
	sent             uint64
	pageFirst        uint64
	asked            time.Time
	question         func(Answer[T])

	order               sessionOrder[T]
	due                 time.Time
	dueIndex, pageIndex int
}

type heldCopy[T Copy] struct {
	text           T
	Number, Before uint64
	at             time.Time
	lost           bool
}

func (w *session[T]) last() uint64 {
	switch {
	case len(w.ready) != 0:
		return w.ready[len(w.ready)-1].Number
	case w.sent != 0:
		return w.sent
	}
	return w.after
}

func (w *session[T]) proven() []heldCopy[T] {
	if len(w.ready) == 0 || len(w.missing) == 0 {
		return w.ready
	}
	copies := w.ready[:len(w.ready)-1]
	for n := len(copies); n != 0 && len(copies)-n < PageMinimum; n-- {
		if number := copies[n-1].Number; copies[n-1].lost || !w.lacks(number) {
			return copies[:n]
		}
	}
	if len(copies) < PageMinimum {
		return nil
	}
	return copies
}

func (w *session[T]) next() uint64 {
	if len(w.missing) == 0 {
		return 0
	}
	return w.missing[len(w.missing)-1]
}

func (w *session[T]) needs() uint64 {
	switch {
	case len(w.missing) == 0 || w.asks != 0 || w.wrong != 0:
		return 0
	case w.blind:
		return w.last() + 1
	}
	return w.next()
}

// Ask retains one question for a session or immediately answers it.
// A foreign mailbox gets a retry without changing the current reader.
func (m *Mail[T]) Ask(now time.Time, id int, request Request, answer func(Answer[T])) {
	if request.Mailbox != m.mailbox {
		answer(Answer[T]{RetryAfter: m.retry().Milliseconds(), Why: Reading})
		return
	}
	m.last = max(m.last, request.Last)
	w := m.sessions[id]
	if w != nil {
		m.touch(w)
		m.waits(w, Reading)
		switch {
		case len(w.page) != 0 && request.After == w.after:
			w.asked, w.question = now, answer
			m.sends(now, w)
			m.ordered(now, w)
			return
		case request.Misfit && !w.distrusts, w.wrong != 0 && len(request.Listed) != 0 && w.wrong != request.Listed[0]:
			m.drop(w)
			w = nil
		case w.sent != 0 && request.After == w.sent:
			m.forgetsPage(w)
			w.after, w.sent, w.hears = w.sent, 0, nil
		case w.sent != 0 || request.After != w.after:
			m.drop(w)
			w = nil
		}
	}
	if w != nil && len(w.ready) == 0 && len(w.missing) == 0 {
		m.drop(w)
		w = nil
	}
	if w == nil {
		if w = m.enters(now, id, request); w == nil {
			answer(Answer[T]{RetryAfter: m.retry().Milliseconds(), Why: Nothing})
			return
		}
	}
	m.comesNear(w)
	w.asked, w.question = now, answer
	if w.wrong != 0 && w.asks == 0 {
		m.asksFor(now, w, w.wrong, false)
	}
	m.goesOut(now, w)
	m.ordered(now, w)
}

// SetMailbox accepts an identity observed by the caller, never one learned from a question.
// A change drops prior pages and invalidates outstanding work and lookups.
func (m *Mail[T]) SetMailbox(mailbox string) {
	if mailbox == m.mailbox {
		return
	}
	for _, w := range m.sessions {
		m.waits(w, Reading)
		m.drop(w)
	}
	m.mailbox, m.nears, m.fars, m.first, m.last = mailbox, sweep[T]{}, sweep[T]{}, 0, 0
	clear(m.served)
}

func (m *Mail[T]) enters(now time.Time, id int, request Request) *session[T] {
	old := sort.Search(len(request.Listed), func(i int) bool { return request.Listed[i] < request.Old })
	if !request.Whole || request.Misfit {
		old = min(old, len(request.Listed)-1)
	}
	if len(request.Listed) == 0 || old == len(request.Listed) {
		return nil
	}
	listed := slices.Clone(request.Listed)
	w := &session[T]{
		sid: request.SID, session: id, came: now, after: request.After,
		dueIndex: -1, pageIndex: -1,
		newest: listed[0], rowed: request.Rowed, listed: listed, missing: listed[old:], unseen: slices.Clone(listed), blind: !request.Whole, whole: request.Whole,
	}
	m.sessions[id] = w
	m.prunesArrivals(now)
	if now.Sub(m.served[id]) >= time.Minute {
		m.came = append(m.came, now)
	}
	if request.Misfit {
		m.distrusts(w)
		m.asksFor(now, w, w.newest, false)
	}
	m.comesNear(w)
	m.joins(w)
	return w
}

func (m *Mail[T]) distrusts(w *session[T]) {
	known := !w.blind
	w.blind, w.distrusts, w.missing = true, true, []uint64{w.newest}
	if known && w.near && !m.needsNear(w) {
		w.near = false
		m.joins(w)
	}
}

func (m *Mail[T]) drop(w *session[T]) {
	m.unorder(w)
	m.due.remove(w)
	m.pages.remove(w)
	m.held -= texts(w.ready) + len(w.aside)
	m.forgetsPage(w)
	delete(m.sessions, w.session)
}

func (m *Mail[T]) forgetsPage(w *session[T]) {
	m.pages.remove(w)
	m.held -= texts(w.page)
	w.page = nil
}

func texts[T Copy](copies []heldCopy[T]) (count int) {
	for _, each := range copies {
		if !each.lost {
			count++
		}
	}
	return count
}

func (m *Mail[T]) takes(now time.Time, way *sweep[T], id int, text T) {
	w := m.sessions[id]
	if w == nil || m.wayOf(w) != way {
		return
	}
	m.touch(w)
	m.misses(now, w, text.BacklogNumber())
	if w.rides && m.wayOf(w) == way && len(w.missing) != 0 && text.BacklogNumber() > w.last() {
		m.links(now, w, text)
	}
	m.goesOut(now, w)
	m.ordered(now, w)
}

func (m *Mail[T]) links(now time.Time, w *session[T], text T) {
	number, before := text.BacklogNumber(), text.BacklogBefore()
	if slices.Contains(w.passed, number) {
		m.found(w, number)
		return
	}
	if before >= number {
		m.asksFor(now, w, number, w.blind)
		return
	}
	if !m.follows(now, w, before) {
		return
	}
	copied := m.keeps(now, w, text)
	if before < w.last() && w.taken {
		m.found(w, number)
		if len(w.missing) == 0 {
			m.passesBy(now, w, copied)
		}
		return
	}
	m.adds(w, copied)
	m.found(w, number)
	m.resumes(w)
}

func (m *Mail[T]) resumes(w *session[T]) {
	for len(w.damaged) == 0 && w.asks == 0 {
		at := slices.IndexFunc(w.aside, func(each heldCopy[T]) bool { return each.Before == w.last() })
		if at < 0 {
			return
		}
		copied := w.aside[at]
		m.adds(w, copied)
		m.found(w, copied.Number)
	}
}

func (m *Mail[T]) follows(now time.Time, w *session[T], before uint64) bool {
	if at := slices.IndexFunc(w.aside, func(each heldCopy[T]) bool { return each.Number == before }); at >= 0 && !m.passesBy(now, w, w.aside[at]) {
		return false
	}
	switch last := w.last(); {
	case before <= last:
		return true
	case before < m.first:
		m.loses(w, before)
		return true
	case w.blind && (w.rides || w.read):
		w.dependency = before
		m.asksFor(now, w, before, true)
	default:
		w.rides = false
		m.distrusts(w)
	}
	return false
}

func (m *Mail[T]) keeps(now time.Time, w *session[T], text T) heldCopy[T] {
	number := text.BacklogNumber()
	if at := slices.IndexFunc(w.aside, func(each heldCopy[T]) bool { return each.Number == number }); at >= 0 {
		return w.aside[at]
	}
	copied := heldCopy[T]{text: text, Number: number, Before: text.BacklogBefore(), at: now}
	w.aside = append(w.aside, copied)
	m.held++
	return copied
}

func (m *Mail[T]) adds(w *session[T], copied heldCopy[T]) {
	w.ready, w.taken = append(w.ready, copied), true
	w.aside = slices.DeleteFunc(w.aside, func(each heldCopy[T]) bool {
		if each.Number < copied.Number {
			m.tellsBeside(w, each.Number)
			m.held--
		}
		return each.Number < copied.Number || each.Number == copied.Number && !copied.lost
	})
}

func (m *Mail[T]) passesBy(now time.Time, w *session[T], copied heldCopy[T]) bool {
	for n := len(w.ready) - 1; n >= 0 && w.ready[n].Number > copied.Before; n-- {
		if !w.ready[n].lost {
			m.held--
		}
		if !w.ready[n].lost || slices.Contains(w.unreadable, w.ready[n].Number) {
			m.tellsBeside(w, w.ready[n].Number)
		}
		w.ready[n] = heldCopy[T]{}
		w.ready = w.ready[:n]
	}
	if !m.follows(now, w, copied.Before) {
		if len(w.missing) == 0 {
			w.missing = []uint64{w.newest}
		}
		return false
	}
	m.adds(w, copied)
	return true
}

func (m *Mail[T]) tellsBeside(w *session[T], number uint64) {
	if slices.Contains(w.passed, number) {
		return
	}
	w.passed = append(w.passed, number)
	w.beside = append(w.beside, number)
}

func (m *Mail[T]) found(w *session[T], number uint64) {
	m.seen(w, number)
	if w.next() == number {
		w.missing, w.blind = w.missing[:len(w.missing)-1], w.distrusts
	}
}

func (m *Mail[T]) seen(w *session[T], number uint64) {
	at, listed := slices.BinarySearchFunc(w.unseen, number, func(a, b uint64) int { return cmp.Compare(b, a) })
	if listed {
		w.unseen = slices.Delete(w.unseen, at, at+1)
	}
}

func (m *Mail[T]) loses(w *session[T], number uint64) {
	m.adds(w, heldCopy[T]{Number: number, Before: w.named(), lost: true})
	for len(w.missing) != 0 && w.next() <= number {
		m.found(w, w.next())
	}
}

func (w *session[T]) named() uint64 {
	named := uint64(0)
	for _, copies := range [2][]heldCopy[T]{w.ready, w.page} {
		for i := len(copies) - 1; i >= 0; i-- {
			switch each := &copies[i]; {
			case each.lost && each.Before > w.after:
				return each.Before
			case each.lost:
				return 0
			case each.Number == named && !w.lacks(named):
				return named
			default:
				named = each.Before
			}
		}
	}
	return 0
}

func (m *Mail[T]) damage(w *session[T], number uint64, unreadable bool) {
	w.damaged = append(w.damaged, number)
	if slices.Contains(w.unreadable, number) {
		return
	}
	if unreadable {
		w.unreadable = append(w.unreadable, number)
	}
	m.alert(w.sid, fmt.Sprintf("copy %d is damaged: the mailbox begins before it, and has no copy of the session there", number))
}

func (m *Mail[T]) recovers(now time.Time, w *session[T]) {
	for len(w.damaged) != 0 && w.asks == 0 {
		number := w.damaged[len(w.damaged)-1]
		for i := len(w.unseen) - 1; i >= 0; i-- {
			if candidate := w.unseen[i]; candidate > w.last() && candidate < number {
				m.asksFor(now, w, candidate, true)
				return
			}
		}
		at := -1
		for i, copied := range w.aside {
			if copied.Number < number && (at < 0 || copied.Number > w.aside[at].Number) && (w.lists(copied.Number) || !w.passesListed(copied)) {
				at = i
			}
		}
		if at >= 0 {
			m.passesBy(now, w, w.aside[at])
			continue
		}
		m.loses(w, number)
		w.damaged = w.damaged[:len(w.damaged)-1]
	}
	m.resumes(w)
}

func (w *session[T]) lacks(number uint64) bool {
	return !w.lists(number) && (w.whole || number > w.listed[len(w.listed)-1])
}

func (w *session[T]) lists(number uint64) bool {
	_, listed := slices.BinarySearchFunc(w.listed, number, func(a, b uint64) int { return cmp.Compare(b, a) })
	return listed
}

func (w *session[T]) passesListed(copied heldCopy[T]) bool {
	before, passed := copied.Before, slices.Clone(w.aside)
	for at := 0; at < len(passed); at++ {
		if passed[at].Number == before {
			before = passed[at].Before
			passed, at = slices.Delete(passed, at, at+1), -1
		}
	}
	return slices.ContainsFunc(slices.Concat(w.ready, passed), func(each heldCopy[T]) bool {
		return !each.lost && each.Number > before && each.Number < copied.Number && w.lists(each.Number)
	})
}

func (m *Mail[T]) leaves(now time.Time, way *sweep[T]) {
	for w := orderPassed(way.riding, way.position); w != nil; w = orderPassed(way.riding, way.position) {
		m.touch(w)
		m.misses(now, w, way.position)
		m.goesOut(now, w)
		m.ordered(now, w)
	}
}

func (m *Mail[T]) misses(now time.Time, w *session[T], reached uint64) {
	for way := m.wayOf(w); w.rides && m.wayOf(w) == way && len(w.missing) != 0 && w.next() < reached; {
		switch next := w.next(); {
		case next < m.first:
			if m.follows(now, w, next) {
				m.found(w, next)
			}
		case next == w.newest:
			m.asksFor(now, w, next, w.blind)
		default:
			w.rides = w.blind
			m.distrusts(w)
		}
	}
}

func (m *Mail[T]) asksFor(now time.Time, w *session[T], number uint64, read bool) {
	w.rides, w.asks, w.askAt, w.heard, w.tries, w.unheard, w.read = false, number, now, now, 0, false, read
	if !slices.Contains(m.asking, w) {
		m.asking = append(m.asking, w)
	}
}

// NextLookup takes the next due number off the queue.
// The caller completes one lookup before taking another, including on an unanswered attempt.
func (m *Mail[T]) NextLookup(now time.Time) (Lookup[T], bool) {
	m.asking = slices.DeleteFunc(m.asking, func(w *session[T]) bool { return m.sessions[w.session] != w })
	for i, w := range m.asking {
		if !w.askAt.After(now) {
			m.asking = slices.Delete(m.asking, i, i+1)
			return Lookup[T]{Session: w.session, SID: w.sid, Number: w.asks, Last: w.tries == LookupTries-1, waiting: w}, true
		}
	}
	return Lookup[T]{}, false
}

// LookedUp records a completed lookup and ignores tokens from a dropped session.
// First is the mailbox's lowest retained number observed after that lookup.
func (m *Mail[T]) LookedUp(now time.Time, lookup Lookup[T], found Finding, text T, first uint64) {
	w := lookup.waiting
	if w == nil || m.sessions[w.session] != w {
		return
	}
	m.touch(w)
	m.first = max(m.first, first)
	number, newest := w.asks, w.asks == w.newest
	if found == FoundBeyond && !newest {
		found = FoundNothing
	}
	if at := slices.IndexFunc(w.aside, func(each heldCopy[T]) bool { return each.Number == number }); found != FoundNothing && at >= 0 {
		found, text = FoundCopy, w.aside[at].text
	}
	if found == FoundCopy && text.BacklogBefore() >= text.BacklogNumber() {
		found = FoundUnread
	}
	switch {
	case found != FoundNothing:
		w.heard, w.unheard = now, false
	case now.Sub(w.heard) >= LookupSilent && !w.unheard:
		w.unheard = true
		m.alert(w.sid, fmt.Sprintf("copy %d is asked for since %s, and no answer comes", number, w.heard.UTC().Format(time.RFC3339)))
	}
	if found == FoundAbsent {
		w.tries++
	}
	if found == FoundNothing || found == FoundAbsent && w.tries < LookupTries {
		w.askAt = now.Add(LookupPause)
		m.asking = append(m.asking, w)
		m.ordered(now, w)
		return
	}
	w.asks = 0
	if found != FoundOther && found != FoundBeyond {
		w.wrong, w.shown, w.told = 0, 0, false
	}
	dependency := w.dependency == number
	if dependency {
		w.dependency = 0
		w.passed = slices.DeleteFunc(w.passed, func(each uint64) bool { return each == number })
		w.beside = slices.DeleteFunc(w.beside, func(each uint64) bool { return each == number })
	}
	switch {
	case found == FoundCopy:
		m.seen(w, number)
		m.keeps(now, w, text)
		m.links(now, w, text)
	case len(w.damaged) != 0 && !dependency:
		m.seen(w, number)
	case found == FoundGone:
		m.loses(w, number)
	case newest && (found == FoundOther || found == FoundBeyond):
		w.wrong = number
		w.shown++
		if !w.told && w.shown > 1 && (found == FoundOther || now.Sub(time.Unix(0, w.rowed)) > RowAge) {
			w.told = true
			m.alert(w.sid, fmt.Sprintf("the row names copy %d as the newest one, and the mailbox has none of the session there", number))
		}
	case !w.read:
		m.distrusts(w)
	default:
		m.seen(w, number)
		m.damage(w, number, found == FoundUnread)
	}
	m.recovers(now, w)
	m.joins(w)
	m.comesNear(w)
	m.goesOut(now, w)
	m.ordered(now, w)
}

func (m *Mail[T]) goesOut(now time.Time, w *session[T]) {
	last, proven := len(w.missing) == 0, w.proven()
	if w.question == nil || len(proven) == 0 {
		return
	}
	lost := 0
	for lost < len(proven) && proven[lost].lost {
		lost++
	}
	if lost == len(proven) && !last && w.ready[lost].lost {
		return
	}
	count := lost
	for count < len(proven) && !proven[count].lost && count-lost < PageMaximum {
		count++
	}
	if lost == 0 && !GoesOut(count, now.Sub(proven[0].at), last) || !m.hasRoomFor(count-lost) {
		return
	}
	w.page = slices.Clone(w.ready[:count])
	w.pageFirst = m.first
	clear(w.ready[:count])
	if w.ready = w.ready[count:]; len(w.ready) == 0 {
		w.ready = nil
	}
	w.sent = w.page[count-1].Number
	w.hears = nil
	for _, number := range w.beside {
		if number < w.sent {
			w.hears = append(w.hears, number)
			if !slices.Contains(w.unreadable, number) {
				m.alert(w.sid, fmt.Sprintf("copy %d stands beside the chain of its session", number))
			}
		}
	}
	w.beside = slices.DeleteFunc(w.beside, func(number uint64) bool { return slices.Contains(w.hears, number) })
	m.answersPage(now, w)
}

func (m *Mail[T]) sends(now time.Time, w *session[T]) {
	if !m.hasRoomFor(texts(w.page)) {
		m.waits(w, Busy)
		return
	}
	m.answersPage(now, w)
}

func (m *Mail[T]) answersPage(now time.Time, w *session[T]) {
	answer := Answer[T]{Beside: w.hears, First: w.pageFirst}
	for _, each := range w.page {
		if each.lost {
			answer.Gone, answer.Behind = each.Number, each.Before
		} else {
			answer.Texts = append(answer.Texts, each.text)
		}
	}
	m.served[w.session] = now
	m.answering += len(answer.Texts)
	question := w.question
	w.question, w.pageAt = nil, now
	question(answer)
}

func (m *Mail[T]) hasRoomFor(copies int) bool {
	return m.answering == 0 || m.answering+copies <= int(HandsOut*AnswerIn.Seconds())
}

func (m *Mail[T]) waits(w *session[T], why string) {
	if question := w.question; question != nil {
		w.question = nil
		question(Answer[T]{RetryAfter: m.retry().Milliseconds(), Why: why})
	}
}

// Tick releases due pages and waits and expires unconfirmed pages and silent sessions.
func (m *Mail[T]) Tick(now time.Time) {
	if now.Sub(m.servedCleaned) >= time.Minute {
		maps.DeleteFunc(m.served, func(_ int, at time.Time) bool { return now.Sub(at) > time.Minute })
		m.servedCleaned = now
	}
	for len(m.due.all) != 0 && !m.due.all[0].due.After(now) {
		m.expires(now, m.due.all[0])
	}
}

func (m *Mail[T]) expires(now time.Time, w *session[T]) {
	m.touch(w)
	m.goesOut(now, w)
	if w.question != nil && now.Sub(w.asked) >= QuestionHold {
		why := Reading
		switch {
		case w.wrong != 0:
			why = WrongRow
		case len(w.ready) != 0 && len(w.missing) == 0:
			why = Busy
		}
		m.waits(w, why)
	}
	if len(w.page) != 0 && now.Sub(w.pageAt) > PageKeep {
		m.forgetsPage(w)
	}
	if now.Sub(w.asked) > SessionKeep {
		m.drop(w)
	} else {
		m.ordered(now, w)
	}
}

// Answered releases copies counted as in flight, including an answer the caller abandoned.
// Each delivered page's texts must be accounted for exactly once.
func (m *Mail[T]) Answered(copies int) { m.answering -= copies }

func (m *Mail[T]) Stats() Stats {
	return Stats{Ways: m.ways, Held: m.held, Waiting: len(m.sessions), Answering: m.answering, Position: m.nears.position}
}
