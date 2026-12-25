package auditreader

import (
	"errors"
	"io"
	"time"

	"github.com/sjawhar/envoy/internal/jsaudit"
)

type ledger struct {
	out     io.Writer
	replica string
	makers  Makers
	minute  time.Duration
	err     error

	heartbeatFrom time.Time
	counting      time.Time
	eventsRead    int
	losses        map[int64]*[2]loss
	readDrops     func(at time.Time)

	seen, seenBefore map[string]struct{}
	lastRead         time.Time

	readingSince time.Time
	lostSince    time.Time
	counted      bool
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

func (l *ledger) roll(at time.Time) {
	if l.counting.IsZero() {
		l.counting = at.Truncate(l.minute)
	}
	if l.counting.Add(l.minute).After(at) {
		return
	}
	if l.readDrops != nil {
		l.readDrops(at)
	}
	for end := l.counting.Add(l.minute); !end.After(at); end = l.counting.Add(l.minute) {
		if !l.lostSince.IsZero() && l.lostSince.Before(end) {
			l.writeDisconnect(end)
			l.lostSince = end
		}
		lost := l.writeLosses(l.counting)
		if !l.heartbeatFrom.IsZero() && !l.counting.Before(l.heartbeatFrom) {
			l.write(heartbeatLine{
				head: l.line(kindHeartbeat), Start: l.counting.UTC(), End: end.UTC(),
				EventsRead: l.eventsRead, EventsDropped: lost, MakersDigest: l.makers.Digest(),
			})
			l.counted = l.eventsRead > 0 && lost == 0 && l.isReading() && !l.counting.Before(l.readingSince)
		}
		l.counting, l.eventsRead = end, 0
		l.seen, l.seenBefore = nil, l.seen
	}
}

func (l *ledger) writeDisconnect(end time.Time) {
	l.write(gapLine{head: l.line(kindGap), Cause: causeDisconnect, Start: l.lostSince.UTC(), End: end.UTC()})
}

func (l *ledger) writeLosses(minute time.Time) (events int) {
	losses := l.losses[minute.UnixNano()]
	delete(l.losses, minute.UnixNano())
	if losses == nil {
		return 0
	}
	for i, lost := range losses {
		if lost.events > 0 {
			l.write(gapLine{head: l.line(kindGap), Cause: lossCauses[i], Start: lost.from.UTC(), End: lost.to.UTC(), EventsDropped: lost.events})
			events += lost.events
		}
	}
	return events
}

func (l *ledger) message(at time.Time, data []byte) (jsaudit.Event, bool) {
	event, err := jsaudit.Read(data)
	if err != nil {
		l.undecoded(at)
		return jsaudit.Event{}, false
	}
	l.event(at, event)
	return event, true
}

func (l *ledger) event(at time.Time, event jsaudit.Event) {
	l.roll(at)
	if l.has(event.ID) {
		return
	}
	if l.seen == nil {
		l.seen = map[string]struct{}{}
	}
	l.seen[event.ID] = struct{}{}
	write, is, err := event.StreamWrite()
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
	return now || before
}

func (l *ledger) undecoded(at time.Time) {
	l.roll(at)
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
	if lost.events == 0 {
		lost.from = from
	}
	lost.to = to
	lost.events += events
	l.counted = false
	if l.isReading() {
		l.readingSince = to
	}
}

func (l *ledger) reading(at time.Time) {
	l.roll(at)
	if l.heartbeatFrom.IsZero() {
		l.heartbeatFrom = at.Truncate(l.minute)
		if l.heartbeatFrom.Before(at) {
			l.heartbeatFrom = l.heartbeatFrom.Add(l.minute)
		}
	}
	if !l.lostSince.IsZero() {
		if at.After(l.lostSince) {
			l.writeDisconnect(at)
		}
		l.lostSince = time.Time{}
	}
	l.readingSince = at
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
	l.roll(at)
	l.writeLosses(l.counting)
	if !l.lostSince.IsZero() {
		l.reading(at)
	}
}

func (l *ledger) isReading() bool { return !l.readingSince.IsZero() && l.lostSince.IsZero() }

func (l *ledger) ready(at time.Time) error {
	l.roll(at)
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
