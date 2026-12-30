package backlog

import (
	"cmp"
	"fmt"
	"slices"
	"sort"
	"time"
)

type fullScanMail struct {
	fullScanPosition
	mailbox    string
	most, held int
	sessions   map[int]*fullScanSession
	served     map[int]time.Time
	asking     []*fullScanSession
	answering  int
	alert      func(sid, what string)
	retry      func() time.Duration
}

func newFullScanMail(most int, ahead, within uint64, alert func(sid, what string)) *fullScanMail {
	return &fullScanMail{fullScanPosition: fullScanPosition{ahead: ahead, within: within}, most: most, sessions: map[int]*fullScanSession{}, served: map[int]time.Time{}, alert: alert, retry: playWait}
}

type fullScanSession struct {
	sid              string
	session          int
	came             time.Time
	after, newest    uint64
	rowed            int64
	ready            []fullScanCopy
	missing          []uint64
	blind, distrusts bool
	taken            bool
	aside            []fullScanCopy
	beside           []uint64
	passed           []uint64
	listed, unseen   []uint64
	damaged          []uint64
	unreadable       map[uint64]bool
	dependency       uint64

	near, rides   bool
	asks          uint64
	askAt, heard  time.Time
	tries         int
	unheard, read bool
	wrong         uint64
	shown         int
	told          bool

	page      []fullScanCopy
	pageAt    time.Time
	hears     []uint64
	sent      uint64
	pageFirst uint64

	asked    time.Time
	question func(Answer[fullText])
}

type fullScanCopy struct {
	fullText
	at   time.Time
	lost bool
}

func (w *fullScanSession) last() uint64 {
	switch {
	case len(w.ready) != 0:
		return w.ready[len(w.ready)-1].Number
	case w.sent != 0:
		return w.sent
	}
	return w.after
}

func (w *fullScanSession) next() uint64 {
	if len(w.missing) == 0 {
		return 0
	}
	return w.missing[len(w.missing)-1]
}

func (w *fullScanSession) needs() uint64 {
	switch {
	case len(w.missing) == 0 || w.asks != 0 || w.wrong != 0:
		return 0
	case w.blind:
		return w.last() + 1
	}
	return w.next()
}

func (m *fullScanMail) ask(now time.Time, session int, request Request, answer func(Answer[fullText])) {
	if request.Mailbox != m.mailbox {
		m.restarts(request.Mailbox)
	}
	m.last = max(m.last, request.Last)
	w := m.sessions[session]
	if w != nil {
		m.waits(w, Reading)
		switch {
		case request.Misfit && !w.distrusts, w.wrong != 0 && len(request.Listed) != 0 && w.wrong != request.Listed[0]:
			m.drop(w)
			w = nil
		case len(w.page) != 0 && request.After == w.after:
			w.asked, w.question = now, answer
			m.sends(now, w)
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
			answer(Answer[fullText]{RetryAfter: m.retry().Milliseconds(), Why: Nothing})
			return
		}
	}
	m.comesNear(w)
	w.asked, w.question = now, answer
	if w.wrong != 0 && w.asks == 0 {
		m.asksFor(now, w, w.wrong, false)
	}
	m.goesOut(now, w)
}

func (m *fullScanMail) restarts(mailbox string) {
	for _, w := range m.sessions {
		m.waits(w, Reading)
		m.drop(w)
	}
	m.mailbox, m.nears, m.fars, m.first, m.last = mailbox, fullScanWay{}, fullScanWay{}, 0, 0
	clear(m.served)
}

func (m *fullScanMail) enters(now time.Time, session int, request Request) *fullScanSession {
	old := sort.Search(len(request.Listed), func(i int) bool { return request.Listed[i] < request.Old })
	if !request.Whole || request.Misfit {
		old = min(old, len(request.Listed)-1)
	}
	if len(request.Listed) == 0 || old == len(request.Listed) {
		return nil
	}
	w := &fullScanSession{
		sid: request.SID, session: session, came: now, after: request.After,
		newest: request.Listed[0], rowed: request.Rowed, missing: slices.Clone(request.Listed[old:]), blind: !request.Whole,
	}
	w.listed, w.unseen = slices.Clone(request.Listed), slices.Clone(w.missing)
	m.sessions[session] = w
	m.came = m.came[sort.Search(len(m.came), func(i int) bool { return now.Sub(m.came[i]) < time.Second }):]
	if now.Sub(m.served[session]) >= time.Minute {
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

func (m *fullScanMail) distrusts(w *fullScanSession) {
	known := !w.blind
	w.blind, w.distrusts, w.missing = true, true, []uint64{w.newest}
	if known && w.near && !m.needsNear(w) {
		w.near = false
		m.joins(w)
	}
}

func (m *fullScanMail) drop(w *fullScanSession) {
	m.held -= fullScanTexts(w.ready) + len(w.aside)
	m.forgetsPage(w)
	delete(m.sessions, w.session)
}

func (m *fullScanMail) forgetsPage(w *fullScanSession) {
	m.held -= fullScanTexts(w.page)
	w.page = nil
}

func fullScanTexts(copies []fullScanCopy) (texts int) {
	for _, each := range copies {
		if !each.lost {
			texts++
		}
	}
	return texts
}

func (m *fullScanMail) takes(now time.Time, way *fullScanWay, session int, text fullText) {
	w := m.sessions[session]
	if w == nil || m.wayOf(w) != way {
		return
	}
	m.misses(now, w, text.Number)
	if w.rides && m.wayOf(w) == way && len(w.missing) != 0 && text.Number > w.last() {
		m.links(now, w, text)
	}
	m.goesOut(now, w)
}

func (m *fullScanMail) links(now time.Time, w *fullScanSession, text fullText) {
	if slices.Contains(w.passed, text.Number) {
		m.found(w, text.Number)
		return
	}
	if text.Before >= text.Number {
		m.asksFor(now, w, text.Number, w.blind)
		return
	}
	if at := slices.IndexFunc(w.aside, func(each fullScanCopy) bool { return each.Number == text.Before }); at >= 0 {
		if !m.passesBy(now, w, w.aside[at]) {
			return
		}
	}
	last := w.last()
	if !m.follows(now, w, text.Before) {
		return
	}
	if text.Before < last && w.taken {
		copied := m.keeps(now, w, text)
		m.found(w, text.Number)
		if len(w.missing) == 0 {
			m.passesBy(now, w, copied)
		}
		return
	}
	copied := fullScanCopy{fullText: text, at: now}
	if at := slices.IndexFunc(w.aside, func(each fullScanCopy) bool { return each.Number == text.Number }); at >= 0 {
		copied = w.aside[at]
		w.aside = slices.Delete(w.aside, at, at+1)
	} else {
		m.held++
	}
	m.adds(w, copied)
	m.found(w, text.Number)
	m.resumes(w)
}

func (m *fullScanMail) resumes(w *fullScanSession) {
	for len(w.damaged) == 0 && w.asks == 0 {
		at := slices.IndexFunc(w.aside, func(each fullScanCopy) bool { return each.Before == w.last() })
		if at < 0 {
			return
		}
		copied := w.aside[at]
		w.aside = slices.Delete(w.aside, at, at+1)
		m.adds(w, copied)
		m.found(w, copied.Number)
	}
}

func (m *fullScanMail) follows(now time.Time, w *fullScanSession, before uint64) bool {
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

func (m *fullScanMail) keeps(now time.Time, w *fullScanSession, text fullText) fullScanCopy {
	if at := slices.IndexFunc(w.aside, func(each fullScanCopy) bool { return each.Number == text.Number }); at >= 0 {
		return w.aside[at]
	}
	copied := fullScanCopy{fullText: text, at: now}
	w.aside = append(w.aside, copied)
	m.held++
	return copied
}

func (m *fullScanMail) adds(w *fullScanSession, copied fullScanCopy) {
	w.ready, w.taken = append(w.ready, copied), true
	w.aside = slices.DeleteFunc(w.aside, func(each fullScanCopy) bool {
		if each.Number >= copied.Number {
			return false
		}
		m.tellsBeside(w, each.Number)
		m.held--
		return true
	})
}

func (m *fullScanMail) passesBy(now time.Time, w *fullScanSession, copied fullScanCopy) bool {
	if at := slices.IndexFunc(w.aside, func(each fullScanCopy) bool { return each.Number == copied.Before }); at >= 0 {
		if !m.passesBy(now, w, w.aside[at]) {
			return false
		}
	}
	for n := len(w.ready) - 1; n >= 0 && w.ready[n].Number > copied.Before; n-- {
		each := w.ready[n]
		switch {
		case !each.lost:
			m.tellsBeside(w, each.Number)
			m.held--
		case w.unreadable[each.Number]:
			m.tellsBeside(w, each.Number)
		}
		w.ready[n] = fullScanCopy{}
		w.ready = w.ready[:n]
	}
	if !m.follows(now, w, copied.Before) {
		if len(w.missing) == 0 {
			w.missing = []uint64{w.newest}
		}
		return false
	}
	w.aside = slices.DeleteFunc(w.aside, func(each fullScanCopy) bool { return each.Number == copied.Number })
	m.adds(w, copied)
	return true
}

func (m *fullScanMail) tellsBeside(w *fullScanSession, number uint64) {
	if slices.Contains(w.passed, number) {
		return
	}
	w.passed = append(w.passed, number)
	w.beside = append(w.beside, number)
	if !w.unreadable[number] {
		m.alert(w.sid, fmt.Sprintf("copy %d stands beside the chain of its session", number))
	}
}

func (m *fullScanMail) found(w *fullScanSession, number uint64) {
	m.seen(w, number)
	if w.next() == number {
		w.missing, w.blind = w.missing[:len(w.missing)-1], w.distrusts
	}
}

func (m *fullScanMail) seen(w *fullScanSession, number uint64) {
	if at := slices.Index(w.unseen, number); at >= 0 {
		w.unseen = slices.Delete(w.unseen, at, at+1)
	}
}

func (m *fullScanMail) loses(w *fullScanSession, number uint64) {
	m.adds(w, fullScanCopy{fullText: fullText{Number: number, Before: w.named()}, lost: true})
	for len(w.missing) != 0 && w.next() <= number {
		m.found(w, w.next())
	}
}

func (w *fullScanSession) named() (newest uint64) {
	taken := slices.Concat(w.page, w.ready)
	for i, each := range taken {
		switch {
		case each.lost:
			newest = max(newest, each.Before)
		case i != 0 && !taken[i-1].lost && each.Before == taken[i-1].Number:
			newest = each.Before
		}
	}
	if newest <= w.after {
		return 0
	}
	return newest
}

func (m *fullScanMail) damage(w *fullScanSession, number uint64, unreadable bool) {
	if slices.Contains(w.damaged, number) {
		return
	}
	w.damaged = append(w.damaged, number)
	slices.Sort(w.damaged)
	if !w.unreadable[number] {
		m.alert(w.sid, fmt.Sprintf("copy %d is damaged: the mailbox begins before it, and has no copy of the session there", number))
	}
	if unreadable {
		if w.unreadable == nil {
			w.unreadable = map[uint64]bool{}
		}
		w.unreadable[number] = true
	}
}

func (m *fullScanMail) recovers(now time.Time, w *fullScanSession) {
	for len(w.damaged) != 0 && w.asks == 0 {
		number := w.damaged[0]
		for i := len(w.unseen) - 1; i >= 0; i-- {
			if candidate := w.unseen[i]; candidate > w.last() && candidate < number {
				m.asksFor(now, w, candidate, true)
				return
			}
		}
		at := -1
		for i, copied := range w.aside {
			if copied.Number > w.last() && copied.Number < number && (at < 0 || copied.Number > w.aside[at].Number) && !m.leavesListed(w, copied) {
				at = i
			}
		}
		if at >= 0 {
			m.passesBy(now, w, w.aside[at])
			continue
		}
		m.loses(w, number)
		w.damaged = w.damaged[1:]
	}
	m.resumes(w)
}

func (m *fullScanMail) leavesListed(w *fullScanSession, copied fullScanCopy) bool {
	if slices.Contains(w.listed, copied.Number) {
		return false
	}
	names := map[uint64]uint64{}
	for _, each := range w.aside {
		names[each.Number] = each.Before
	}
	root := copied.Before
	for before, beside := names[root]; beside; before, beside = names[root] {
		root = before
	}
	for _, each := range w.ready {
		if !each.lost && each.Number > root && slices.Contains(w.listed, each.Number) {
			return true
		}
	}
	return false
}

func (m *fullScanMail) leaves(now time.Time, way *fullScanWay) {
	for _, w := range m.sessions {
		if w.rides && m.wayOf(w) == way && len(w.missing) != 0 && w.next() < way.position {
			m.misses(now, w, way.position)
			m.goesOut(now, w)
		}
	}
}

func (m *fullScanMail) misses(now time.Time, w *fullScanSession, reached uint64) {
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

func (m *fullScanMail) asksFor(now time.Time, w *fullScanSession, number uint64, read bool) {
	w.rides, w.asks, w.askAt, w.heard, w.tries, w.unheard, w.read = false, number, now, now, 0, false, read
	if !slices.Contains(m.asking, w) {
		m.asking = append(m.asking, w)
	}
}

func (m *fullScanMail) asksNext(now time.Time) *fullScanSession {
	m.asking = slices.DeleteFunc(m.asking, func(w *fullScanSession) bool { return m.sessions[w.session] != w })
	for i, w := range m.asking {
		if !w.askAt.After(now) {
			m.asking = slices.Delete(m.asking, i, i+1)
			return w
		}
	}
	return nil
}

func (m *fullScanMail) answered(now time.Time, w *fullScanSession, found Finding, text fullText, first uint64) {
	if m.sessions[w.session] != w {
		return
	}
	m.first = max(m.first, first)
	number, newest := w.asks, w.asks == w.newest
	if found == FoundBeyond && !newest {
		found = FoundNothing
	}
	if found == FoundCopy && text.Before >= text.Number {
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
}

func (m *fullScanMail) goesOut(now time.Time, w *fullScanSession) {
	last := len(w.missing) == 0
	proven := w.ready
	if !last && len(proven) != 0 {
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
	w.hears, w.beside = w.beside, nil
	m.answersPage(now, w)
}

func (m *fullScanMail) sends(now time.Time, w *fullScanSession) {
	if !m.hasRoomFor(fullScanTexts(w.page)) {
		m.waits(w, Busy)
		return
	}
	m.answersPage(now, w)
}

func (m *fullScanMail) answersPage(now time.Time, w *fullScanSession) {
	answer := Answer[fullText]{Beside: w.hears, First: w.pageFirst}
	for _, each := range w.page {
		if each.lost {
			answer.Gone, answer.Behind = each.Number, each.Before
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

func (m *fullScanMail) hasRoomFor(copies int) bool {
	return m.answering == 0 || m.answering+copies <= int(HandsOut*AnswerIn.Seconds())
}

func (m *fullScanMail) waits(w *fullScanSession, why string) {
	if question := w.question; question != nil {
		w.question = nil
		question(Answer[fullText]{RetryAfter: m.retry().Milliseconds(), Why: why})
	}
}

func (m *fullScanMail) tick(now time.Time) {
	for _, w := range m.sessions {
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
		}
	}
}

type fullScanWay struct {
	position uint64
	since    time.Time
}

type fullScanPosition struct {
	nears, fars  fullScanWay
	within, last uint64
	ahead        uint64
	ways         int
	came         []time.Time
	first        uint64
}

type fullScanWork struct {
	way         *fullScanWay
	mailbox     string
	from, until uint64
	count       int
}

type fullScanRead struct {
	session int
	text    fullText
}

func (p *fullScanPosition) pauses(now time.Time, way *fullScanWay) bool {
	p.came = p.came[sort.Search(len(p.came), func(i int) bool { return now.Sub(p.came[i]) < time.Second }):]
	return len(p.came) >= Rush && now.Sub(way.since) < RushHold
}

func (m *fullScanMail) needsNear(w *fullScanSession) bool {
	return m.last <= m.within || w.needs() > m.last-m.within
}

func (m *fullScanMail) comesNear(w *fullScanSession) {
	if !w.near && m.needsNear(w) {
		w.near = true
		m.joins(w)
	}
}

func (m *fullScanMail) wayOf(w *fullScanSession) *fullScanWay {
	if w.near {
		return &m.nears
	}
	return &m.fars
}

func (m *fullScanMail) joins(w *fullScanSession) {
	way := m.wayOf(w)
	w.rides = way.position != 0 && w.needs() >= way.position
}

func (m *fullScanMail) turn(now time.Time) *fullScanWay {
	near, far := m.waited(&m.nears), m.waited(&m.fars)
	switch {
	case near.IsZero() && far.IsZero():
		return nil
	case near.IsZero():
		return &m.fars
	case !far.IsZero() && now.Sub(far) >= FarWait && now.Sub(now.Truncate(time.Minute)) < FarShare:
		return &m.fars
	}
	return &m.nears
}

func (m *fullScanMail) work(now time.Time) (work fullScanWork) {
	way := m.turn(now)
	if way == nil {
		return work
	}
	next := m.wanted(way)
	if way.position != 0 && next == 0 {
		*way = fullScanWay{}
		m.waited(way)
	}
	if m.pauses(now, way) {
		way.position = 0
		return work
	}
	if way.position == 0 {
		next = m.begins(way)
	}
	room := Batch
	if m.most != 0 {
		m.makesRoom(Batch)
		if room = min(room, m.most-m.held); room <= 0 {
			return work
		}
	}
	if next-way.position > m.ahead {
		way.position = next
	}
	work.way, work.mailbox, work.from = way, m.mailbox, way.position
	work.until = m.wantedTo(way, next, work.from+uint64(room)-1)
	work.count = int(min(uint64(room), work.until-work.from+1))
	return work
}

func (m *fullScanMail) waited(way *fullScanWay) (first time.Time) {
	for _, w := range m.sessions {
		if m.wayOf(w) == way && w.needs() != 0 && (first.IsZero() || w.came.Before(first)) {
			first = w.came
		}
	}
	switch {
	case first.IsZero():
		*way = fullScanWay{}
	case way.since.IsZero():
		way.since = first
	}
	return first
}

func (m *fullScanMail) begins(way *fullScanWay) (from uint64) {
	for _, w := range m.sessions {
		if m.wayOf(w) != way {
			continue
		}
		needs := w.needs()
		w.rides = needs != 0
		if needs != 0 && (from == 0 || needs < from) {
			from = needs
		}
	}
	way.position = from
	m.ways++
	return from
}

func (m *fullScanMail) wanted(way *fullScanWay) (lowest uint64) {
	for _, w := range m.sessions {
		if !w.rides || m.wayOf(w) != way {
			continue
		}
		if needs := w.needs(); needs != 0 && (lowest == 0 || needs < lowest) {
			lowest = needs
		}
	}
	if lowest != 0 {
		lowest = max(lowest, way.position)
	}
	return lowest
}

func (m *fullScanMail) wantedTo(way *fullScanWay, next, limit uint64) (highest uint64) {
	highest = next
	for _, w := range m.sessions {
		if !w.rides || m.wayOf(w) != way || len(w.missing) == 0 {
			continue
		}
		if w.blind {
			highest = max(highest, min(limit, w.next()))
		}
		if at := sort.Search(len(w.missing), func(i int) bool { return w.missing[i] <= limit }); at < len(w.missing) {
			highest = max(highest, w.missing[at])
		}
	}
	return highest
}

func (m *fullScanMail) brought(now time.Time, work fullScanWork, reads []fullScanRead, through, first uint64) {
	if work.mailbox != m.mailbox {
		return
	}
	m.first = max(m.first, first)
	for _, each := range reads {
		m.takes(now, work.way, each.session, each.text)
	}
	work.way.position = max(work.way.position, through+1)
	m.leaves(now, work.way)
}

func (m *fullScanMail) makesRoom(wanted int) {
	if m.most-m.held >= wanted {
		return
	}
	var kept []*fullScanSession
	for _, w := range m.sessions {
		if len(w.page) != 0 {
			kept = append(kept, w)
		}
	}
	slices.SortFunc(kept, func(a, b *fullScanSession) int {
		return cmp.Or(a.pageAt.Compare(b.pageAt), cmp.Compare(a.session, b.session))
	})
	for _, w := range kept {
		if m.most-m.held >= wanted {
			return
		}
		m.forgetsPage(w)
	}
}
