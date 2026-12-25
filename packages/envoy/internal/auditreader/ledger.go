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
	losses        [2]loss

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
	for end := l.counting.Add(l.minute); !end.After(at); end = l.counting.Add(l.minute) {
		lost := l.writeLosses()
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

func (l *ledger) writeLosses() (events int) {
	for i, lost := range l.losses {
		if lost.events > 0 {
			l.write(gapLine{head: l.line(kindGap), Cause: lossCauses[i], Start: lost.from.UTC(), End: lost.to.UTC(), EventsDropped: lost.events})
			events += lost.events
		}
	}
	l.losses = [2]loss{}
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
	from := l.lastRead
	if from.IsZero() {
		from = at
	}
	l.lose(lossUndecoded, from, at, 1)
}

func (l *ledger) dropped(from, to time.Time, events int) {
	l.lose(lossDrop, from, to, events)
}

func (l *ledger) lose(cause int, from, to time.Time, events int) {
	l.roll(to)
	lost := &l.losses[cause]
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
		l.write(gapLine{head: l.line(kindGap), Cause: causeDisconnect, Start: l.lostSince.UTC(), End: at.UTC()})
		l.lostSince = time.Time{}
	}
	l.readingSince = at
	l.counted = false
}

func (l *ledger) lost(from time.Time) {
	if l.isReading() {
		l.lostSince = from
		l.counted = false
	}
}

func (l *ledger) stopped(at time.Time) {
	l.roll(at)
	l.writeLosses()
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
