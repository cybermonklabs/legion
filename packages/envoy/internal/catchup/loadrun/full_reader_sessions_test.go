//go:build catchupload

package loadrun

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"sort"
	"time"
)

const (
	// A session whose old mail is still being read asks again after fullOldLeast to fullOldMost. Only these questions
	// tell a reader that starts anew who waits, so the upper end is what the death of one costs.
	fullOldLeast = 5 * time.Second
	fullOldMost  = 30 * time.Second
	// fullOldHolds is how long the reader keeps a question whose page is not ready.
	fullOldHolds = 2 * time.Second
	// fullOldPage is how many copies are worth a question and a receipt while others are still read.
	fullOldPage = 20
	// fullOldKeeps is how long the reader keeps a page that went out, since its answer can get lost.
	fullOldKeeps = 15 * time.Second
	// fullOldForgets is how long after its last question the reader still reads for a session. One that is there asks
	// again within fullOldMost.
	fullOldForgets = 45 * time.Second
	// fullOldRowAge is how old a row is at least when the mailbox has to have the copy that it names.
	fullOldRowAge = time.Minute
	// fullOldAsksIn is how long the reader waits before it asks the leader for the same number again, and fullOldUnheard how
	// long it does without a word before that is an alert.
	fullOldAsksIn  = 50 * time.Millisecond
	fullOldUnheard = 2 * time.Minute
	// fullOldHandsOut is how many copies a second the servers handed out when every session came back at once and all of
	// its copies lay ready.
	fullOldHandsOut = 56_000
	// fullOldInTime is half of the time that a replica still waits when the reader has kept a question for longest.
	fullOldInTime = 500 * time.Millisecond
)

// fullOldWait is how long a session waits before it asks for its old mail again. All of them can have been told so at
// one moment, and are not to come back at one.
func fullOldWait() time.Duration { return fullOldLeast + rand.N(fullOldMost-fullOldLeast) }

// fullGoesOut says whether a page is worth a question and a receipt: it is the last one that the reader has for the
// session, or full enough, or its first copy has been ready since long enough.
func fullGoesOut(ready int, waits time.Duration, last bool) bool {
	return ready != 0 && (last || ready >= fullOldPage || waits >= fullOldLeast)
}

// fullOldRequest asks the reader for the next page of SID behind After. Listed is what fan-out's row says of the
// session's copies above After, the newest first, and Whole that the row reaches down to After. Old is the number below
// which a copy is the reader's, as the replica saw it: were each to look for itself, they could send a session back and
// forth. Last is the mailbox's last number then. Misfit says that the copies do not bear the row out, and Rowed is when the copy that it names as the newest was
// stored.
type fullOldRequest struct {
	SID      string   `json:"sid"`
	Question uint64   `json:"question"`
	After    uint64   `json:"after"`
	Listed   []uint64 `json:"listed"`
	Whole    bool     `json:"whole,omitempty"`
	Old      uint64   `json:"old"`
	Last     uint64   `json:"last"`
	Mailbox  string   `json:"mailbox"`
	Rowed    int64    `json:"rowed"`
	Misfit   bool     `json:"misfit,omitempty"`
}

// fullOldAnswer is a page, which more can follow, or with RetryAfter a wait in milliseconds, and Why it is one. Gone and
// Beside are what the session has lost, as in the answer of a replica.
type fullOldAnswer struct {
	Texts      []fullText `json:"texts,omitempty"`
	Gone       uint64     `json:"gone,omitempty"`
	First      uint64     `json:"first,omitempty"`
	Beside     []uint64   `json:"beside,omitempty"`
	RetryAfter int64      `json:"retry_after_ms,omitempty"`
	Why        string     `json:"why,omitempty"`
}

const (
	fullOldReading  = "reading"
	fullOldBusy     = "busy"
	fullOldNothing  = "nothing to serve"
	fullOldWrongRow = "the row's newest number is wrong"
)

// fullOldMail is what the reader of old copies knows and decides: which copies the sessions that ask still lack, what is
// to be read next, and when a page goes out. It reads nothing itself and has no clock, so that a test can take it through
// a whole return. Whoever calls it holds a lock.
type fullOldMail struct {
	fullPosition
	// mailbox is the identity of the mailbox from which all that it holds comes.
	mailbox string
	// most is how many copies it holds at most, and held how many it does; 0 sets no limit.
	most, held int
	sessions   map[int]*fullOldSession
	served     map[int]time.Time
	due, pages fullOldDue
	// asking is who has the leader asked for a copy, each in its turn.
	asking []*fullOldSession
	// answering is the copies in answers that the server has not taken yet.
	answering int
	alert     func(sid, what string)
}

func newFullOldMail(most int, ahead, within uint64, alert func(sid, what string)) *fullOldMail {
	return &fullOldMail{fullPosition: fullPosition{ahead: ahead, within: within}, most: most, sessions: map[int]*fullOldSession{}, served: map[int]time.Time{}, pages: fullOldDue{page: true}, alert: alert}
}

// fullOldSession is a session that lacks old copies.
type fullOldSession struct {
	sid     string
	session int
	came    time.Time
	// after is the place that the last question named, and newest the newest copy by a row that was stored at rowed.
	after, newest uint64
	rowed         int64
	// ready is what goes out next, the oldest copy first, and missing the numbers that are known of those behind it, the
	// newest first. blind says that there can be others before the oldest one of missing: then every copy of the session
	// is taken from the last one on. distrusts says that the row counts no longer.
	ready            []fullOldCopy
	missing          []uint64
	blind, distrusts bool
	// taken says that the reader had the last copy itself, so that the next one has to name just that.
	taken bool
	// aside is copies that name one before the last one. Which of them stands beside the chain a later copy says. beside is
	// those of which the session is still to hear.
	aside  []fullOldCopy
	beside []uint64

	// near says which way up is the session's, and rides that this one has passed nothing yet that it lacks.
	near, rides bool
	// asks is the number that is asked for at the leader, at askAt the next time, and tries how often the leader has had
	// nothing there. heard is when it last said something, and unheard that the alert for its silence is out. read says
	// that every number between the last copy and asks has been read for the session.
	asks          uint64
	askAt, heard  time.Time
	tries         int
	unheard, read bool
	// wrong is a newest number of the row that is not a copy of the session, shown how often the leader has said so, and
	// told that the alert is out.
	wrong uint64
	shown int
	told  bool

	// page is what went out last, at pageAt, and sent the last copy in it, or 0.
	page      []fullOldCopy
	pageAt    time.Time
	hears     []uint64
	sent      uint64
	pageFirst uint64

	asked    time.Time
	question func(fullOldAnswer)

	order               fullOldOrder
	due                 time.Time
	dueIndex, pageIndex int
}

type fullOldCopy struct {
	fullText
	at time.Time
	// lost says that there is no text: the session is told that this copy is lost, and each one between it and the last.
	lost bool
}

// last is the copy behind which the next one follows.
func (w *fullOldSession) last() uint64 {
	switch {
	case len(w.ready) != 0:
		return w.ready[len(w.ready)-1].Number
	case w.sent != 0:
		return w.sent
	}
	return w.after
}

// next is the oldest copy that is known to be missing, or 0.
func (w *fullOldSession) next() uint64 {
	if len(w.missing) == 0 {
		return 0
	}
	return w.missing[len(w.missing)-1]
}

// needs is the first number that has to be read for w on a way up, or 0.
func (w *fullOldSession) needs() uint64 {
	switch {
	case len(w.missing) == 0 || w.asks != 0 || w.wrong != 0:
		return 0
	case w.blind:
		return w.last() + 1
	}
	return w.next()
}

// ask takes the question of a session. answer gets the page or a wait, at the latest after fullOldHolds, and may not
// wait for anything itself.
func (m *fullOldMail) ask(now time.Time, session int, request fullOldRequest, answer func(fullOldAnswer)) {
	if request.Mailbox != m.mailbox {
		m.restarts(request.Mailbox)
	}
	m.last = max(m.last, request.Last)
	w := m.sessions[session]
	if w != nil {
		m.touch(w)
		m.waits(w, fullOldReading)
		switch {
		case request.Misfit && !w.distrusts, w.wrong != 0 && len(request.Listed) != 0 && w.wrong != request.Listed[0]:
			m.drop(w)
			w = nil
		case len(w.page) != 0 && request.After == w.after:
			w.asked, w.question = now, answer
			m.sends(now, w)
			m.ordered(now, w)
			return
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
		if w = m.enters(now, session, request); w == nil {
			answer(fullOldAnswer{RetryAfter: fullOldWait().Milliseconds(), Why: fullOldNothing})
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

// restarts drops all that came from another mailbox than the one with this identity.
func (m *fullOldMail) restarts(mailbox string) {
	for _, w := range m.sessions {
		m.waits(w, fullOldReading)
		m.drop(w)
	}
	m.mailbox, m.nears, m.fars, m.first, m.last = mailbox, fullWay{}, fullWay{}, 0, 0
	clear(m.served)
}

// enters begins with what the row says, or with nobody where the reader has nothing to serve. It has the old copies, and
// those that the row does not name: these lie before the oldest one that it does.
func (m *fullOldMail) enters(now time.Time, session int, request fullOldRequest) *fullOldSession {
	old := sort.Search(len(request.Listed), func(i int) bool { return request.Listed[i] < request.Old })
	if !request.Whole || request.Misfit {
		old = min(old, len(request.Listed)-1)
	}
	if len(request.Listed) == 0 || old == len(request.Listed) {
		return nil
	}
	w := &fullOldSession{
		sid: request.SID, session: session, came: now, after: request.After,
		dueIndex: -1, pageIndex: -1,
		newest: request.Listed[0], rowed: request.Rowed, missing: slices.Clone(request.Listed[old:]), blind: !request.Whole,
	}
	m.sessions[session] = w
	if now.Sub(m.served[session]) >= time.Minute {
		m.came = append(m.came, now)
	}
	if request.Misfit {
		// It can be the newest number that is wrong. Then everything would be read for a copy that is not there.
		m.distrusts(w)
		m.asksFor(now, w, w.newest, false)
	}
	m.comesNear(w)
	m.joins(w)
	return w
}

// distrusts has only the newest number of the row count. All before it comes from the chain.
func (m *fullOldMail) distrusts(w *fullOldSession) {
	m.held -= len(w.aside)
	known := !w.blind
	w.aside, w.blind, w.distrusts, w.missing = nil, true, true, []uint64{w.newest}
	if known && w.near && !m.needsNear(w) {
		// Its last copy can be days older than what the row named.
		w.near = false
		m.joins(w)
	}
}

func (m *fullOldMail) drop(w *fullOldSession) {
	m.unorder(w)
	m.due.remove(w)
	m.pages.remove(w)
	m.held -= fullTexts(w.ready) + len(w.aside)
	m.forgetsPage(w)
	delete(m.sessions, w.session)
}

func (m *fullOldMail) forgetsPage(w *fullOldSession) {
	m.pages.remove(w)
	m.held -= fullTexts(w.page)
	w.page = nil
}

// fullTexts is how many of copies have a text.
func fullTexts(copies []fullOldCopy) (texts int) {
	for _, each := range copies {
		if !each.lost {
			texts++
		}
	}
	return texts
}

// takes has one copy of a session that way came to. What the session misses before it can send the session to the other way,
// and then nobody has read for it what lies before this copy.
func (m *fullOldMail) takes(now time.Time, way *fullWay, session int, text fullText) {
	w := m.sessions[session]
	if w == nil || m.wayOf(w) != way {
		return
	}
	m.touch(w)
	m.misses(now, w, text.Number)
	if w.rides && m.wayOf(w) == way && len(w.missing) != 0 && text.Number > w.last() {
		m.links(now, w, text)
	}
	m.goesOut(now, w)
	m.ordered(now, w)
}

// links puts a copy where the chain has it, since the row proves nothing. It has to name the last one that was taken, and the
// first one can name one before the session's own place too. Where it names a later one, that copy is missing. If every
// number since the last one has been read, the leader is asked for it, and else the row did not name it.
func (m *fullOldMail) links(now time.Time, w *fullOldSession, text fullText) {
	if at := slices.IndexFunc(w.aside, func(each fullOldCopy) bool { return each.Number == text.Before }); at >= 0 {
		m.passesBy(w, w.aside[at])
	}
	last := w.last()
	switch before := text.Before; {
	case before > last && before < m.first:
		m.loses(w, before)
	case before > last && w.blind && (w.rides || w.read):
		m.asksFor(now, w, before, true)
		return
	case before > last:
		w.rides = false
		m.distrusts(w)
		return
	case before < last && w.taken:
		w.aside = append(w.aside, fullOldCopy{fullText: text, at: now})
		m.held++
		m.found(w, text.Number)
		if len(w.missing) == 0 {
			m.passesBy(w, w.aside[len(w.aside)-1])
		}
		return
	}
	m.adds(w, fullOldCopy{fullText: text, at: now})
	m.held++
	m.found(w, text.Number)
}

// adds has a copy be the last one. Those that a later one has passed by stand beside the chain.
func (m *fullOldMail) adds(w *fullOldSession, copied fullOldCopy) {
	w.ready, w.taken = append(w.ready, copied), true
	for _, each := range w.aside {
		m.tellsBeside(w, each.Number)
	}
	m.held -= len(w.aside)
	w.aside = nil
}

// passesBy has the chain go through copied, which was put aside, and not through the copies that were taken behind the one
// that it names.
func (m *fullOldMail) passesBy(w *fullOldSession, copied fullOldCopy) {
	for n := len(w.ready) - 1; n >= 0 && w.ready[n].Number > copied.Before; n-- {
		if !w.ready[n].lost {
			m.tellsBeside(w, w.ready[n].Number)
			m.held--
		}
		w.ready[n] = fullOldCopy{}
		w.ready = w.ready[:n]
	}
	w.aside = slices.DeleteFunc(w.aside, func(each fullOldCopy) bool { return each.Number == copied.Number })
	m.adds(w, copied)
}

// tellsBeside has the session hear of a copy that stands beside its chain. It can be mail that stands nowhere else.
func (m *fullOldMail) tellsBeside(w *fullOldSession, number uint64) {
	w.beside = append(w.beside, number)
	m.alert(w.sid, fmt.Sprintf("copy %d stands beside the chain of its session", number))
}

// found takes number off what is missing. From there on the row says what follows, where it counts.
func (m *fullOldMail) found(w *fullOldSession, number uint64) {
	if w.next() == number {
		w.missing, w.blind = w.missing[:len(w.missing)-1], w.distrusts
	}
}

// loses has the session be told that number is lost, and each copy between it and the last one.
func (m *fullOldMail) loses(w *fullOldSession, number uint64) {
	m.adds(w, fullOldCopy{fullText: fullText{Number: number}, lost: true})
	for len(w.missing) != 0 && w.next() <= number {
		m.found(w, w.next())
	}
}

// leaves looks after those whose number way has passed without its copy.
func (m *fullOldMail) leaves(now time.Time, way *fullWay) {
	for w := fullOrderPassed(way.riding, way.position); w != nil; w = fullOrderPassed(way.riding, way.position) {
		m.touch(w)
		m.misses(now, w, way.position)
		m.goesOut(now, w)
		m.ordered(now, w)
	}
}

// misses has w leave the ride where a number below reached did not bring its copy, for whatever reason. It rides on where
// every number since its last copy has been read for it, since then it needs nothing from before. Once it has changed to the other
// way, reached says nothing about it.
func (m *fullOldMail) misses(now time.Time, w *fullOldSession, reached uint64) {
	for way := m.wayOf(w); w.rides && m.wayOf(w) == way && len(w.missing) != 0 && w.next() < reached; {
		switch next := w.next(); {
		case next < m.first:
			m.loses(w, next)
		case next == w.newest:
			m.asksFor(now, w, next, w.blind)
		default:
			w.rides = w.blind
			m.distrusts(w)
		}
	}
}

// asksFor has the leader be asked for a copy. The session leaves the ride until it is there, or lost.
func (m *fullOldMail) asksFor(now time.Time, w *fullOldSession, number uint64, read bool) {
	w.rides, w.asks, w.askAt, w.heard, w.tries, w.unheard, w.read = false, number, now, now, 0, false, read
	if !slices.Contains(m.asking, w) {
		m.asking = append(m.asking, w)
	}
}

// fullOldFound is what the leader has said about a number.
type fullOldFound int

const (
	// fullFoundNothing says that there was no word that says anything, and fullFoundAbsent that the leader has nothing there,
	// although the mailbox begins before and ends behind.
	fullFoundNothing fullOldFound = iota
	fullFoundAbsent
	// fullFoundCopy says that the session's copy came, and fullFoundUnread that a copy stands there which cannot be read as
	// one of ours.
	fullFoundCopy
	fullFoundUnread
	// fullFoundGone says that the mailbox begins behind the number, and fullFoundBeyond that it ends before.
	fullFoundGone
	fullFoundBeyond
	// fullFoundOther says that another session's copy stands there.
	fullFoundOther
)

// asksNext is whose number the leader is to be asked for next, or nobody. The numbers take turns, so that one for which no
// answer comes holds up no other.
func (m *fullOldMail) asksNext(now time.Time) *fullOldSession {
	m.asking = slices.DeleteFunc(m.asking, func(w *fullOldSession) bool { return m.sessions[w.session] != w })
	for i, w := range m.asking {
		if !w.askAt.After(now) {
			m.asking = slices.Delete(m.asking, i, i+1)
			return w
		}
	}
	return nil
}

// answered takes what the leader has said about the number that w asks for, in a mailbox that begins with first.
func (m *fullOldMail) answered(now time.Time, w *fullOldSession, found fullOldFound, text fullText, first uint64) {
	if m.sessions[w.session] != w {
		return
	}
	m.touch(w)
	m.first = max(m.first, first)
	number, newest := w.asks, w.asks == w.newest
	if found == fullFoundBeyond && !newest {
		found = fullFoundNothing
	}
	switch {
	case found != fullFoundNothing:
		w.heard, w.unheard = now, false
	case now.Sub(w.heard) >= fullOldUnheard && !w.unheard:
		w.unheard = true
		m.alert(w.sid, fmt.Sprintf("copy %d is asked for since %s, and no answer comes", number, w.heard.UTC().Format(time.RFC3339)))
	}
	if found == fullFoundAbsent {
		w.tries++
	}
	if found == fullFoundNothing || found == fullFoundAbsent && w.tries < fullAsks {
		w.askAt = now.Add(fullOldAsksIn)
		m.asking = append(m.asking, w)
		m.ordered(now, w)
		return
	}
	w.asks = 0
	switch {
	case found == fullFoundCopy:
		w.wrong, w.shown, w.told = 0, 0, false
		m.links(now, w, text)
	case found == fullFoundGone:
		m.loses(w, number)
	case newest && (found == fullFoundOther || found == fullFoundBeyond):
		w.wrong = number
		w.shown++
		if !w.told && w.shown > 1 && (found == fullFoundOther || now.Sub(time.Unix(0, w.rowed)) > fullOldRowAge) {
			w.told = true
			m.alert(w.sid, fmt.Sprintf("the row names copy %d as the newest one, and the mailbox has none of the session there", number))
		}
	case !w.read:
		m.distrusts(w)
	default:
		m.alert(w.sid, fmt.Sprintf("copy %d is damaged: the mailbox begins before it, and has no copy of the session there", number))
		m.loses(w, number)
	}
	m.joins(w)
	m.comesNear(w)
	m.goesOut(now, w)
	m.ordered(now, w)
}

// goesOut answers the open question of w with a page, where one is ready. It names the loss that lies before its copies, and
// ends before the next one.
func (m *fullOldMail) goesOut(now time.Time, w *fullOldSession) {
	last := len(w.missing) == 0
	proven := w.ready
	if !last && len(proven) != 0 {
		// Whether the last one stands beside the chain says only the next one.
		proven = proven[:len(proven)-1]
	}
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
	for count < len(proven) && !proven[count].lost && count-lost < plainPageMax {
		count++
	}
	if lost == 0 && !fullGoesOut(count, now.Sub(proven[0].at), last) || !m.hasRoomFor(count-lost) {
		return
	}
	w.page = slices.Clone(w.ready[:count])
	w.pageFirst = m.first
	clear(w.ready[:count])
	if w.ready = w.ready[count:]; len(w.ready) == 0 {
		w.ready = nil
	}
	w.sent = w.page[count-1].Number
	w.hears, w.beside = w.beside, nil
	m.answersPage(now, w)
}

// sends answers with the page that went out before.
func (m *fullOldMail) sends(now time.Time, w *fullOldSession) {
	if !m.hasRoomFor(fullTexts(w.page)) {
		m.waits(w, fullOldBusy)
		return
	}
	m.answersPage(now, w)
}

func (m *fullOldMail) answersPage(now time.Time, w *fullOldSession) {
	answer := fullOldAnswer{Beside: w.hears, First: w.pageFirst}
	for _, each := range w.page {
		if each.lost {
			answer.Gone = each.Number
		} else {
			answer.Texts = append(answer.Texts, each.fullText)
		}
	}
	m.served[w.session] = now
	m.answering += len(answer.Texts)
	question := w.question
	w.question, w.pageAt = nil, now
	question(answer)
}

// hasRoomFor says whether the server can still take an answer with so many copies in time.
func (m *fullOldMail) hasRoomFor(copies int) bool {
	return m.answering == 0 || m.answering+copies <= int(fullOldHandsOut*fullOldInTime.Seconds())
}

func (m *fullOldMail) waits(w *fullOldSession, why string) {
	if question := w.question; question != nil {
		w.question = nil
		question(fullOldAnswer{RetryAfter: fullOldWait().Milliseconds(), Why: why})
	}
}

// tick does what is due by the time alone.
func (m *fullOldMail) tick(now time.Time) {
	for len(m.due.all) != 0 && !m.due.all[0].due.After(now) {
		w := m.due.all[0]
		m.touch(w)
		m.goesOut(now, w)
		if w.question != nil && now.Sub(w.asked) >= fullOldHolds {
			why := fullOldReading
			switch {
			case w.wrong != 0:
				why = fullOldWrongRow
			case len(w.ready) != 0 && len(w.missing) == 0:
				why = fullOldBusy
			}
			m.waits(w, why)
		}
		if len(w.page) != 0 && now.Sub(w.pageAt) > fullOldKeeps {
			m.forgetsPage(w)
		}
		if now.Sub(w.asked) > fullOldForgets {
			m.drop(w)
		} else {
			m.ordered(now, w)
		}
	}
}
