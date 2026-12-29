//go:build catchupload

package loadrun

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
}

func newFullScanMail(most int, ahead, within uint64, alert func(sid, what string)) *fullScanMail {
	return &fullScanMail{fullScanPosition: fullScanPosition{ahead: ahead, within: within}, most: most, sessions: map[int]*fullScanSession{}, served: map[int]time.Time{}, alert: alert}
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
	question func(fullOldAnswer)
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

func (m *fullScanMail) ask(now time.Time, session int, request fullOldRequest, answer func(fullOldAnswer)) {
	if request.Mailbox != m.mailbox {
		m.restarts(request.Mailbox)
	}
	m.last = max(m.last, request.Last)
	w := m.sessions[session]
	if w != nil {
		m.waits(w, fullOldReading)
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
}

func (m *fullScanMail) restarts(mailbox string) {
	for _, w := range m.sessions {
		m.waits(w, fullOldReading)
		m.drop(w)
	}
	m.mailbox, m.nears, m.fars, m.first, m.last = mailbox, fullScanWay{}, fullScanWay{}, 0, 0
	clear(m.served)
}

func (m *fullScanMail) enters(now time.Time, session int, request fullOldRequest) *fullScanSession {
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
	m.sessions[session] = w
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
	m.held -= len(w.aside)
	known := !w.blind
	w.aside, w.blind, w.distrusts, w.missing = nil, true, true, []uint64{w.newest}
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
	if at := slices.IndexFunc(w.aside, func(each fullScanCopy) bool { return each.Number == text.Before }); at >= 0 {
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
		w.aside = append(w.aside, fullScanCopy{fullText: text, at: now})
		m.held++
		m.found(w, text.Number)
		if len(w.missing) == 0 {
			m.passesBy(w, w.aside[len(w.aside)-1])
		}
		return
	}
	m.adds(w, fullScanCopy{fullText: text, at: now})
	m.held++
	m.found(w, text.Number)
}

func (m *fullScanMail) adds(w *fullScanSession, copied fullScanCopy) {
	w.ready, w.taken = append(w.ready, copied), true
	for _, each := range w.aside {
		m.tellsBeside(w, each.Number)
	}
	m.held -= len(w.aside)
	w.aside = nil
}

func (m *fullScanMail) passesBy(w *fullScanSession, copied fullScanCopy) {
	for n := len(w.ready) - 1; n >= 0 && w.ready[n].Number > copied.Before; n-- {
		if !w.ready[n].lost {
			m.tellsBeside(w, w.ready[n].Number)
			m.held--
		}
		w.ready[n] = fullScanCopy{}
		w.ready = w.ready[:n]
	}
	w.aside = slices.DeleteFunc(w.aside, func(each fullScanCopy) bool { return each.Number == copied.Number })
	m.adds(w, copied)
}

func (m *fullScanMail) tellsBeside(w *fullScanSession, number uint64) {
	w.beside = append(w.beside, number)
	m.alert(w.sid, fmt.Sprintf("copy %d stands beside the chain of its session", number))
}

func (m *fullScanMail) found(w *fullScanSession, number uint64) {
	if w.next() == number {
		w.missing, w.blind = w.missing[:len(w.missing)-1], w.distrusts
	}
}

func (m *fullScanMail) loses(w *fullScanSession, number uint64) {
	m.adds(w, fullScanCopy{fullText: fullText{Number: number}, lost: true})
	for len(w.missing) != 0 && w.next() <= number {
		m.found(w, w.next())
	}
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

func (m *fullScanMail) answered(now time.Time, w *fullScanSession, found fullOldFound, text fullText, first uint64) {
	if m.sessions[w.session] != w {
		return
	}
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

func (m *fullScanMail) sends(now time.Time, w *fullScanSession) {
	if !m.hasRoomFor(fullScanTexts(w.page)) {
		m.waits(w, fullOldBusy)
		return
	}
	m.answersPage(now, w)
}

func (m *fullScanMail) answersPage(now time.Time, w *fullScanSession) {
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

func (m *fullScanMail) hasRoomFor(copies int) bool {
	return m.answering == 0 || m.answering+copies <= int(fullOldHandsOut*fullOldInTime.Seconds())
}

func (m *fullScanMail) waits(w *fullScanSession, why string) {
	if question := w.question; question != nil {
		w.question = nil
		question(fullOldAnswer{RetryAfter: fullOldWait().Milliseconds(), Why: why})
	}
}

func (m *fullScanMail) tick(now time.Time) {
	for _, w := range m.sessions {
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
	return len(p.came) >= fullOldRush && now.Sub(way.since) < fullOldRushes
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
	case !far.IsZero() && now.Sub(far) >= fullFarWaits && now.Sub(now.Truncate(time.Minute)) < fullFarShare:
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
	room := fullOldBatch
	if m.most != 0 {
		m.makesRoom(fullOldBatch)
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
