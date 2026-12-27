package auditreader

import (
	"errors"
	"io"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/jsaudit"
)

type ledger struct {
	out          io.Writer
	replica      string
	makers       Makers
	minute       time.Duration
	err          error
	fence        func(time.Time) bool
	readingEpoch func() time.Time

	heartbeatFrom time.Time
	counting      time.Time
	eventsRead    int
	losses        map[int64]*[2]loss

	seen, seenBefore map[string]struct{}
	lastRead         time.Time
	overlap          bool
	overlapIDs       map[string]struct{}
	prefixes         []*idPrefix

	readingSince    time.Time
	lostSince       time.Time
	counted         bool
	unfencedUntil   time.Time
	readingFloor    time.Time
	pendingReadings []readingInterval
	stopAt          time.Time
}

type idPrefix struct {
	ids     map[string]struct{}
	waiting int
}

type readingInterval struct {
	epoch, lost time.Time
}

type loss struct {
	from, to time.Time
	events   int
}

var lossCauses = [2]string{causeDrop, causeUndecoded}

const (
	lossDrop = iota
	lossUndecoded
)

func (l *ledger) line(kind string) head {
	return head{Schema: Schema, Kind: kind, Replica: l.replica}
}

func (l *ledger) write(line any) {
	if l.err == nil {
		l.err = writeTo(l.out, line)
	}
}

func (l *ledger) isOver(at time.Time) bool {
	return !l.counting.IsZero() && !l.counting.Add(l.minute).After(at)
}

func (l *ledger) unfenced(at time.Time) (until time.Time) {
	until = at.Truncate(l.minute).Add(l.minute)
	if end := l.counting.Add(l.minute); until.Before(end) {
		until = end
	}
	l.unfencedUntil, l.counted = until, false
	return until
}

func (l *ledger) startOverlap() {
	l.overlap = true
}

func (l *ledger) endOverlap() *idPrefix {
	l.overlap = false
	if len(l.overlapIDs) == 0 {
		l.overlapIDs = nil
		return nil
	}
	prefix := &idPrefix{ids: l.overlapIDs}
	l.prefixes = append(l.prefixes, prefix)
	l.overlapIDs = nil
	return prefix
}

func (l *ledger) releasePrefix(prefix *idPrefix) {
	for i, frozen := range l.prefixes {
		if frozen == prefix {
			l.prefixes = slices.Delete(l.prefixes, i, i+1)
			break
		}
	}
	if l.seen == nil {
		l.seen = prefix.ids
	} else {
		for id := range prefix.ids {
			l.seen[id] = struct{}{}
		}
	}
}

func (l *ledger) forgetIDs() {
	l.seen, l.seenBefore, l.overlapIDs = nil, nil, nil
	l.prefixes = nil
}

func (l *ledger) protect(id string) {
	if l.overlap {
		if l.overlapIDs == nil {
			l.overlapIDs = map[string]struct{}{}
		}
		l.overlapIDs[id] = struct{}{}
	}
}

func (l *ledger) readingAllowed(at time.Time) bool {
	return l.stopAt.IsZero() || !at.After(l.stopAt)
}

func (l *ledger) resume() {
	for len(l.pendingReadings) != 0 {
		interval := l.pendingReadings[0]
		if l.readingAllowed(interval.epoch) && l.isOver(interval.epoch) {
			return
		}
		l.pendingReadings = slices.Delete(l.pendingReadings, 0, 1)
		l.applyReading(interval)
	}
	if l.isReading() || l.readingEpoch == nil {
		return
	}
	epoch := l.readingEpoch()
	if epoch.IsZero() || !l.readingAllowed(epoch) {
		return
	}
	l.qualify(epoch)
	if !l.isOver(epoch) {
		l.startReading(epoch)
	}
}

func (l *ledger) rememberReading(epoch, lost time.Time) {
	if !epoch.IsZero() {
		l.qualify(epoch)
	}
	interval := readingInterval{epoch: epoch, lost: lost}
	if len(l.pendingReadings) != 0 || (l.readingAllowed(epoch) && l.isOver(epoch)) {
		l.pendingReadings = append(l.pendingReadings, interval)
		if !lost.IsZero() {
			l.lost(lost)
			l.counted = false
		}
		return
	}
	l.applyReading(interval)
}

func (l *ledger) applyReading(interval readingInterval) {
	if !interval.epoch.IsZero() && l.readingAllowed(interval.epoch) && !l.isReading() {
		if !interval.lost.IsZero() && !interval.lost.After(interval.epoch) && !l.lostSince.IsZero() {
			return
		}
		l.startReading(interval.epoch)
	}
	if !interval.lost.IsZero() {
		l.lost(interval.lost)
	}
}

func (l *ledger) roll(at time.Time) {
	if !l.stopAt.IsZero() && at.After(l.stopAt) {
		at = l.stopAt
	}
	if l.counting.IsZero() {
		l.counting = at.Truncate(l.minute)
	}
	l.resume()
	rolled := l.isOver(at)
	for l.isOver(at) {
		end := l.counting.Add(l.minute)
		fenced := (l.fence == nil || l.fence(end)) && !l.counting.Before(l.unfencedUntil)
		l.resume()
		if !l.lostSince.IsZero() && l.lostSince.Before(end) {
			l.writeDisconnect(end)
			l.lostSince = end
		}
		lost := l.writeLosses(l.counting)
		covered := l.eventsRead > 0 && lost == 0
		l.counted = false
		if !l.heartbeatFrom.IsZero() && !l.counting.Before(l.heartbeatFrom) && (fenced || !covered) {
			l.write(heartbeatLine{
				head: l.line(kindHeartbeat), Start: l.counting.UTC(), End: end.UTC(),
				EventsRead: l.eventsRead, EventsDropped: lost, MakersDigest: l.makers.Digest(),
			})
			l.counted = covered && l.isReading() && !l.counting.Before(l.readingSince)
		}
		l.counting, l.eventsRead = end, 0
		l.resume()
	}
	if rolled {
		l.seen, l.seenBefore = nil, l.seen
	}
}

func (l *ledger) writeDisconnect(end time.Time) {
	l.write(gapLine{head: l.line(kindGap), Cause: causeDisconnect, Start: l.lostSince.UTC(), End: end.UTC()})
}

func (l *ledger) writeLosses(minute time.Time) (events int) {
	for _, gap := range l.takeLosses(minute.UnixNano()) {
		l.write(gap)
		events += gap.EventsDropped
	}
	return events
}

func (l *ledger) takeLosses(minute int64) (gaps []gapLine) {
	losses := l.losses[minute]
	delete(l.losses, minute)
	if losses == nil {
		return nil
	}
	for i, lost := range losses {
		if lost.events > 0 {
			gaps = append(gaps, gapLine{head: l.line(kindGap), Cause: lossCauses[i], Start: lost.from.UTC(), End: lost.to.UTC(), EventsDropped: lost.events})
		}
	}
	return gaps
}

func (l *ledger) message(at time.Time, data []byte) (jsaudit.Event, bool) {
	event, ok := l.decode(at, data)
	if !ok {
		return jsaudit.Event{}, false
	}
	write, is, err := event.StreamWrite()
	l.event(at, event, write, is, err)
	return event, true
}

func (l *ledger) decode(at time.Time, data []byte) (jsaudit.Event, bool) {
	event, err := jsaudit.Read(data)
	if err != nil {
		l.undecoded(at)
		return jsaudit.Event{}, false
	}
	return event, true
}

func (l *ledger) event(at time.Time, event jsaudit.Event, write jsaudit.StreamWrite, is bool, err error) {
	if l.has(event.ID) {
		l.protect(event.ID)
		return
	}
	l.protect(event.ID)
	if !l.overlap {
		if l.seen == nil {
			l.seen = map[string]struct{}{}
		}
		l.seen[event.ID] = struct{}{}
	}
	if err != nil {
		l.undecoded(at)
		return
	}
	l.eventsRead++
	l.lastRead = at
	if is {
		l.write(newWriteLine(l.line(kindWrite), event, write, !write.ByAccount && l.makers.Has(event.Client.User)))
	}
}

func (l *ledger) has(id string) bool {
	_, now := l.seen[id]
	_, before := l.seenBefore[id]
	_, overlap := l.overlapIDs[id]
	for _, prefix := range l.prefixes {
		if _, frozen := prefix.ids[id]; frozen {
			return true
		}
	}
	return now || before || overlap
}

func (l *ledger) undecoded(at time.Time) {
	from := l.lastRead
	if from.IsZero() {
		from = at
	}
	l.lose(lossUndecoded, l.counting, from, at, 1)
}

func (l *ledger) dropped(from, to time.Time, events int) {
	if from.Before(l.counting) {
		from = l.counting
	}
	first := from.Truncate(l.minute)
	minutes := 1
	if to.After(first) {
		minutes = int((to.Sub(first) + l.minute - 1) / l.minute)
	}
	for i := range minutes {
		minute := first.Add(time.Duration(i) * l.minute)
		start, end := minute, minute.Add(l.minute)
		if start.Before(from) {
			start = from
		}
		if end.After(to) {
			end = to
		}
		share := events / minutes
		if i < events%minutes {
			share++
		}
		l.lose(lossDrop, minute, start, end, max(1, share))
	}
}

func (l *ledger) lose(cause int, minute, from, to time.Time, events int) {
	if l.losses == nil {
		l.losses = map[int64]*[2]loss{}
	}
	if l.losses[minute.UnixNano()] == nil {
		l.losses[minute.UnixNano()] = new([2]loss)
	}
	lost := &l.losses[minute.UnixNano()][cause]
	if lost.events == 0 || from.Before(lost.from) {
		lost.from = from
	}
	if lost.events == 0 || to.After(lost.to) {
		lost.to = to
	}
	lost.events += events
	if to.After(l.readingFloor) {
		l.readingFloor = to
	}
	l.counted = false
	if l.isReading() {
		l.readingSince = to
	}
}

func (l *ledger) reading(at time.Time) {
	l.roll(at)
	l.startReading(at)
}

func (l *ledger) qualify(at time.Time) {
	if !l.readingAllowed(at) {
		return
	}
	if l.heartbeatFrom.IsZero() {
		l.heartbeatFrom = at.Truncate(l.minute)
		if l.heartbeatFrom.Before(at) {
			l.heartbeatFrom = l.heartbeatFrom.Add(l.minute)
		}
	}
}

func (l *ledger) startReading(at time.Time) {
	if !l.readingAllowed(at) {
		return
	}
	l.qualify(at)
	if !l.lostSince.IsZero() {
		if at.After(l.lostSince) {
			l.writeDisconnect(at)
		}
		l.lostSince = time.Time{}
	}
	l.readingSince = at
	if l.readingFloor.After(l.readingSince) {
		l.readingSince = l.readingFloor
	}
	l.counted = false
}

func (l *ledger) lost(from time.Time) {
	if !l.isReading() {
		return
	}
	l.lostSince = from
	l.counted = false
	if from.Before(l.counting) {
		l.writeDisconnect(l.counting)
		l.lostSince = l.counting
	}
}

func (l *ledger) stopped(at time.Time) {
	if l.stopAt.IsZero() {
		l.stopAt = at
	}
	at = l.stopAt
	l.roll(at)
	for len(l.pendingReadings) != 0 {
		interval := l.pendingReadings[0]
		l.pendingReadings = slices.Delete(l.pendingReadings, 0, 1)
		l.applyReading(interval)
	}
	var gaps []gapLine
	for _, minute := range slices.Sorted(maps.Keys(l.losses)) {
		gaps = append(gaps, l.takeLosses(minute)...)
	}
	slices.SortStableFunc(gaps, func(a, b gapLine) int { return a.Start.Compare(b.Start) })
	for _, gap := range gaps {
		if gap.Start.After(l.lostSince) {
			l.endDisconnect(at)
		}
		l.write(gap)
	}
	l.endDisconnect(at)
}

func (l *ledger) endDisconnect(at time.Time) {
	if !l.lostSince.IsZero() && l.lostSince.Before(at) {
		l.reading(at)
	}
}

func (l *ledger) isReading() bool { return !l.readingSince.IsZero() && l.lostSince.IsZero() }

func (l *ledger) ready(at time.Time) error {
	switch {
	case l.err != nil:
		return l.err
	case !l.isReading():
		return errors.New("the reader is not reading the hub's audit events")
	case at.Sub(l.lastRead) > l.minute:
		return errors.New("the reader has read no audit event in the last minute")
	case !l.counted:
		return errors.New("the reader's latest heartbeat does not count a whole minute since the reader's start or its latest gap")
	}
	return nil
}
