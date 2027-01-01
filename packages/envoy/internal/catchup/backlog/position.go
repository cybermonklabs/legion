package backlog

import (
	"cmp"
	"slices"
	"sort"
	"time"
)

type sweep[T Copy] struct {
	position        uint64
	since           time.Time
	riding, waiting *sessionOrder[T]
	generation      uint64
}

type position[T Copy] struct {
	nears, fars  sweep[T]
	within, last uint64
	ahead        uint64
	ways         int
	came         []time.Time
	first        uint64
	hadRoom      time.Time
}

func (p *position[T]) prunesArrivals(now time.Time) {
	p.came = p.came[sort.Search(len(p.came), func(i int) bool { return now.Sub(p.came[i]) < time.Second }):]
}

func (p *position[T]) pauses(now time.Time, w *sweep[T]) bool {
	p.prunesArrivals(now)
	return len(p.came) >= Rush && now.Sub(w.since) < RushHold
}

func (m *Mail[T]) needsNear(w *session[T]) bool {
	return m.last <= m.within || w.needs() > m.last-m.within
}

func (m *Mail[T]) comesNear(w *session[T]) {
	if !w.near && m.needsNear(w) {
		w.near = true
		m.joins(w)
	}
}

func (m *Mail[T]) wayOf(w *session[T]) *sweep[T] {
	if w.near {
		return &m.nears
	}
	return &m.fars
}

func (m *Mail[T]) joins(w *session[T]) {
	way := m.wayOf(w)
	w.rides = way.position != 0 && w.needs() >= way.position
}

func (m *Mail[T]) turn(now time.Time) *sweep[T] {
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

// Work requests the next inclusive range, or returns Count zero when reading must wait.
// The caller completes that work before requesting another range.
func (m *Mail[T]) Work(now time.Time) (work Work[T]) {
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
		m.makesRoom(Batch * m.average)
		if room = min(room, (m.most-m.held)/m.average); room <= 0 {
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
		room = min(room, (m.most-m.held)/m.average)
	}
	work.Reach = m.wantedTo(way, next, work.From+uint64(room)-1)
	return work
}

func (m *Mail[T]) waited(way *sweep[T]) (first time.Time) {
	for _, root := range [2]*sessionOrder[T]{way.riding, way.waiting} {
		if root != nil && (first.IsZero() || root.came.Before(first)) {
			first = root.came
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

func (m *Mail[T]) begins(way *sweep[T]) (from uint64) {
	way.waiting = orderMove(way.waiting, way.riding)
	way.riding, way.waiting = way.waiting, nil
	way.generation++
	if first := orderFirst(way.riding); first != nil {
		from = first.number
	}
	way.position = from
	m.ways++
	return from
}

func (m *Mail[T]) wanted(way *sweep[T]) (lowest uint64) {
	if first := orderFirst(way.riding); first != nil {
		lowest = max(first.number, way.position)
	}
	return lowest
}

func (m *Mail[T]) wantedTo(way *sweep[T], next, limit uint64) uint64 {
	return max(next, orderThrough(way.riding, limit))
}

// Brought records the copies and highest examined number for a completed Work token.
// First is the mailbox's lowest retained number observed after reading.
func (m *Mail[T]) Brought(now time.Time, work Work[T], reads []Read[T], through, first uint64) {
	if work.Mailbox != m.mailbox {
		return
	}
	m.first = max(m.first, first)
	for _, each := range reads {
		m.takes(now, work.way, each.Session, each.Text)
	}
	work.way.position = max(work.way.position, through+1)
	m.leaves(now, work.way)
}

func (m *Mail[T]) makesRoom(wanted int) {
	if m.most-m.held >= wanted {
		return
	}
	for m.most-m.held < wanted && len(m.pages.all) != 0 {
		m.forgetsPage(m.pages.all[0])
	}
}

func (m *Mail[T]) givesBack(now time.Time) {
	if now.Sub(m.hadRoom) < PageKeep {
		return
	}
	m.hadRoom = now
	var waiting []*session[T]
	for _, w := range m.sessions {
		if len(w.proven()) == 0 && bytesOf(w.ready)+bytesOf(w.aside) != 0 {
			waiting = append(waiting, w)
		}
	}
	slices.SortFunc(waiting, func(a, b *session[T]) int {
		return cmp.Or(b.came.Compare(a.came), cmp.Compare(b.session, a.session))
	})
	for _, w := range waiting {
		if m.held <= m.most/2 {
			return
		}
		m.waits(w, w.why())
		m.drop(w)
	}
}
