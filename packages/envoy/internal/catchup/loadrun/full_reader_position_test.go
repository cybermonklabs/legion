//go:build catchupload

package loadrun

import (
	"cmp"
	"slices"
	"sort"
	"time"
)

const (
	// fullOldBatch is how many copies the consumer brings at a time.
	fullOldBatch = 1000
	// While fullOldRush new sessions came in the last second the reader reads nothing: what it read now it would have to
	// read again for those that are still to come. For one way up it waits so for fullOldRushes at most, or sessions that
	// come in a steady stream would keep it from ever ending one.
	fullOldRush   = 100
	fullOldRushes = 15 * time.Second
	// Once a far session has waited for fullFarWaits, the first fullFarShare of each minute belong to the far ones, or near
	// ones that come without an end would keep them from ever getting their mail.
	fullFarWaits = 10 * time.Minute
	fullFarShare = 15 * time.Second
)

// fullWay is a way up through the mailbox. It only goes up, and a session rides where the first number that has to be read
// for it lies at the position or above. The others wait behind. So no copy that is held waits for one below it.
type fullWay struct {
	// position is the number that is read next, or 0 before a way up, and since when the first session of this one came.
	position uint64
	since    time.Time
}

// fullPosition is where the reader stands in the mailbox. The near sessions have a way up of their own, which goes first: one
// session that was away for days would have all others wait until everything since then has been read. The far ones' way
// keeps its place meanwhile.
type fullPosition struct {
	nears, fars fullWay
	// within is how many of the mailbox's newest numbers the first one that a near session needs is among, and last the
	// mailbox's last number that a question has named.
	within, last uint64
	// ahead is how far the next wanted number can lie before a new consumer there costs less than to read on.
	ahead uint64
	// ways counts the ways up.
	ways int
	// came is when the new sessions of the last second did.
	came []time.Time
	// first is a number with which the mailbox has been seen to begin. It can begin with a later one by now.
	first uint64
}

// fullOldWork is what way reads next in mailbox: count copies at most from the number from on, and none behind until.
type fullOldWork struct {
	way         *fullWay
	mailbox     string
	from, until uint64
	count       int
}

// fullOldRead is a copy as the consumer brought it.
type fullOldRead struct {
	session int
	text    fullText
}

// pauses says whether so many sessions come that way neither begins nor goes on, and begins anew after that.
func (p *fullPosition) pauses(now time.Time, way *fullWay) bool {
	p.came = p.came[sort.Search(len(p.came), func(i int) bool { return now.Sub(p.came[i]) < time.Second }):]
	return len(p.came) >= fullOldRush && now.Sub(way.since) < fullOldRushes
}

// needsNear says whether the first number that w needs is among the newest ones.
func (m *fullOldMail) needsNear(w *fullOldSession) bool {
	return m.last <= m.within || w.needs() > m.last-m.within
}

// comesNear has w be a near one where what it needs is. It stays one while the mailbox grows, or who has waited longest would
// have to wait for all others.
func (m *fullOldMail) comesNear(w *fullOldSession) {
	if !w.near && m.needsNear(w) {
		w.near = true
		m.joins(w)
	}
}

// wayOf is the way up on which w rides, or for which it waits.
func (m *fullOldMail) wayOf(w *fullOldSession) *fullWay {
	if w.near {
		return &m.nears
	}
	return &m.fars
}

// joins has w ride where its way up has passed nothing yet that it needs.
func (m *fullOldMail) joins(w *fullOldSession) {
	way := m.wayOf(w)
	w.rides = way.position != 0 && w.needs() >= way.position
}

// turn is the way up that goes on now, or nil where nobody needs anything.
func (m *fullOldMail) turn(now time.Time) *fullWay {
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

// work is what the way up reads next, and there is nothing where its count is 0. The caller reads it and hands it to brought
// before it asks again.
func (m *fullOldMail) work(now time.Time) (work fullOldWork) {
	way := m.turn(now)
	if way == nil {
		return work
	}
	next := m.wanted(way)
	if way.position != 0 && next == 0 {
		*way = fullWay{}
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
		// Who comes while the consumer is brought there does not ride where a number before is needed.
		way.position = next
	}
	work.way, work.mailbox, work.from = way, m.mailbox, way.position
	work.until = m.wantedTo(way, next, work.from+uint64(room)-1)
	work.count = int(min(uint64(room), work.until-work.from+1))
	return work
}

// waited is when the first of those came who need something that is to be read on way. Where nobody does, the way is over.
func (m *fullOldMail) waited(way *fullWay) (first time.Time) {
	for _, w := range m.sessions {
		if m.wayOf(w) == way && w.needs() != 0 && (first.IsZero() || w.came.Before(first)) {
			first = w.came
		}
	}
	switch {
	case first.IsZero():
		*way = fullWay{}
	case way.since.IsZero():
		way.since = first
	}
	return first
}

// begins has way begin at the lowest number that anybody needs of those whose way it is. From there all of them ride.
func (m *fullOldMail) begins(way *fullWay) (from uint64) {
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

// wanted is the lowest number that is to be read for one who rides on way, or 0.
func (m *fullOldMail) wanted(way *fullWay) (lowest uint64) {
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

// wantedTo is the highest number up to limit that is to be read for one who rides on way, and next where that is higher.
func (m *fullOldMail) wantedTo(way *fullWay, next, limit uint64) (highest uint64) {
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

// brought takes what the consumer read for work up to through, in a mailbox that began with first before that.
func (m *fullOldMail) brought(now time.Time, work fullOldWork, reads []fullOldRead, through, first uint64) {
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

// makesRoom frees pages that went out, the oldest first, until as many copies as wanted can come. Their sessions can have
// got them.
func (m *fullOldMail) makesRoom(wanted int) {
	if m.most-m.held >= wanted {
		return
	}
	var kept []*fullOldSession
	for _, w := range m.sessions {
		if len(w.page) != 0 {
			kept = append(kept, w)
		}
	}
	slices.SortFunc(kept, func(a, b *fullOldSession) int {
		return cmp.Or(a.pageAt.Compare(b.pageAt), cmp.Compare(a.session, b.session))
	})
	for _, w := range kept {
		if m.most-m.held >= wanted {
			return
		}
		m.forgetsPage(w)
	}
}
