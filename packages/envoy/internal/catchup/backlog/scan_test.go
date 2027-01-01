package backlog

import (
	"cmp"
	"slices"
	"sort"
	"time"
)

type fullScanMail struct{ *Mail[fullText] }

func newFullScanMail(most int, ahead, within uint64, alert func(sid, what string)) fullScanMail {
	return fullScanMail{New[fullText](most, 1, ahead, within, playWait, alert)}
}

func (m fullScanMail) tick(now time.Time) {
	for _, w := range m.sessions {
		m.expires(now, w)
	}
}

func (m fullScanMail) turn(now time.Time) *sweep[fullText] {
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

func (m fullScanMail) work(now time.Time) (work Work[fullText]) {
	way := m.turn(now)
	if way == nil {
		return work
	}
	next := m.wanted(way)
	if way.position != 0 && next == 0 {
		way.position, way.since = 0, time.Time{}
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
			m.givesBack(now)
			return work
		}
		m.hadRoom = now
	}
	if next-way.position > m.ahead {
		way.position = next
	}
	work.way, work.Mailbox, work.From = way, m.mailbox, way.position
	work.Until = m.wantedTo(way, next, work.From+uint64(room)-1)
	work.Count = int(min(uint64(room), work.Until-work.From+1))
	room = 2 * Batch
	if m.most != 0 {
		room = min(room, m.most-m.held)
	}
	work.Reach = m.wantedTo(way, next, work.From+uint64(room)-1)
	return work
}

func (m fullScanMail) waited(way *sweep[fullText]) (first time.Time) {
	for _, w := range m.sessions {
		if m.wayOf(w) == way && w.needs() != 0 && (first.IsZero() || w.came.Before(first)) {
			first = w.came
		}
	}
	switch {
	case first.IsZero():
		way.position, way.since = 0, time.Time{}
	case way.since.IsZero():
		way.since = first
	}
	return first
}

func (m fullScanMail) begins(way *sweep[fullText]) (from uint64) {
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

func (m fullScanMail) wanted(way *sweep[fullText]) (lowest uint64) {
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

func (m fullScanMail) wantedTo(way *sweep[fullText], next, limit uint64) (highest uint64) {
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

func (m fullScanMail) brought(now time.Time, work Work[fullText], reads []Read[fullText], through, first uint64) {
	if work.Mailbox != m.mailbox {
		return
	}
	m.first = max(m.first, first)
	for _, each := range reads {
		m.takes(now, work.way, each.Session, each.Text)
	}
	work.way.position = max(work.way.position, through+1)
	for _, w := range m.sessions {
		if w.rides && m.wayOf(w) == work.way && len(w.missing) != 0 && w.next() < work.way.position {
			m.misses(now, w, work.way.position)
			m.goesOut(now, w)
			m.ordered(now, w)
		}
	}
}

func (m fullScanMail) makesRoom(wanted int) {
	var kept []*session[fullText]
	for _, w := range m.sessions {
		if len(w.page) != 0 {
			kept = append(kept, w)
		}
	}
	slices.SortFunc(kept, func(a, b *session[fullText]) int {
		return cmp.Or(a.pageAt.Compare(b.pageAt), cmp.Compare(a.session, b.session))
	})
	for _, w := range kept {
		if m.most-m.held >= wanted {
			return
		}
		m.forgetsPage(w)
	}
}
