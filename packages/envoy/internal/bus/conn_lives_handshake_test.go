package bus

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func handBuiltLife(t *testing.T, capacity int) *connLife {
	t.Helper()
	l := &connLife{reports: make(chan nats.Status, capacity), checks: make(chan reconnectRead), settles: make(chan chan struct{}), quit: make(chan struct{}), life: make(chan struct{})}
	go l.drain()
	t.Cleanup(func() { l.end(nats.CLOSED) })
	return l
}

func taken(t *testing.T, l *connLife) {
	t.Helper()
	testwait.Until(t, "the drain to take every report in the listener", func() (int, bool) {
		queued := len(l.reports)
		return queued, queued == 0
	})
	read := reconnectRead{acted: make(chan struct{})}
	testwait.Returns(t, "the drain to take a read of the reconnect count", func() { l.checks <- read })
	testwait.Receive(t, "the drain to act on the read of the reconnect count", read.acted)
}

func report(t *testing.T, l *connLife, statuses ...nats.Status) (ended bool) {
	t.Helper()
	life := l.current()
	for _, status := range statuses {
		l.reports <- status
		taken(t, l)
	}
	return !lifeCurrent(life)
}

func TestAFailedHandshakesReconnectingEndsNoLife(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name             string
		before, statuses []nats.Status
		ends             bool
	}{
		{"a drop", nil, []nats.Status{nats.RECONNECTING}, true},
		{"a failed handshake after the drop", []nats.Status{nats.RECONNECTING}, []nats.Status{nats.CONNECTING, nats.RECONNECTING}, false},
		{"three failed handshakes and one that succeeds", []nats.Status{nats.RECONNECTING},
			[]nats.Status{nats.CONNECTING, nats.RECONNECTING, nats.CONNECTING, nats.RECONNECTING, nats.CONNECTING, nats.RECONNECTING, nats.CONNECTING, nats.CONNECTED}, false},
		{"a drop after the reconnect", []nats.Status{nats.RECONNECTING, nats.CONNECTING, nats.CONNECTED}, []nats.Status{nats.RECONNECTING}, true},
		{"a failed handshake whose CONNECTING nats.go dropped", []nats.Status{nats.RECONNECTING}, []nats.Status{nats.RECONNECTING}, true},
		{"a disconnect during a handshake", []nats.Status{nats.RECONNECTING, nats.CONNECTING}, []nats.Status{nats.DISCONNECTED}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			l := handBuiltLife(t, 10)
			report(t, l, row.before...)
			if ended := report(t, l, row.statuses...); ended != row.ends {
				t.Fatalf("after %v, the reports %v ended the life: %v, want %v", row.before, row.statuses, ended, row.ends)
			}
		})
	}
}

func TestADrainBehindAFullListenerEndsTheLifeOfAnyDropItMayHaveMissed(t *testing.T) {
	t.Parallel()
	fiveAttempts := []nats.Status{
		nats.CONNECTING, nats.RECONNECTING, nats.CONNECTING, nats.RECONNECTING,
		nats.CONNECTING, nats.RECONNECTING, nats.CONNECTING, nats.RECONNECTING,
		nats.CONNECTING, nats.CONNECTED,
	}
	for _, row := range []struct {
		name    string
		queued  []nats.Status
		dropped nats.Status
		after   []nats.Status
	}{
		{"a drop's RECONNECTING dropped, then an attempt succeeds", fiveAttempts, nats.RECONNECTING,
			[]nats.Status{nats.CONNECTING, nats.CONNECTED}},
		{"a drop's RECONNECTING dropped, then an attempt fails and one succeeds", fiveAttempts, nats.RECONNECTING,
			[]nats.Status{nats.CONNECTING, nats.RECONNECTING, nats.CONNECTING, nats.CONNECTED}},
		{"a drop's RECONNECTING dropped, and the server stays down", fiveAttempts, nats.RECONNECTING, nil},
		{"a CONNECTED dropped, then the next drop", fiveAttempts[:len(fiveAttempts)-1], nats.CONNECTED,
			[]nats.Status{nats.RECONNECTING}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			l := handBuiltLife(t, len(row.queued))
			report(t, l, nats.RECONNECTING)
			release, held := make(chan struct{}), make(chan struct{})
			var lives []<-chan struct{}
			hold := func() {
				lives = append(lives, l.current())
				if len(lives) == 1 {
					close(held)
					<-release
				}
			}
			l.reportTaken.Store(&hold)
			l.reports <- nats.CONNECTING
			l.reports <- nats.RECONNECTING
			testwait.Receive(t, "the drain to hold at a failed handshake's RECONNECTING", held)
			for _, status := range row.queued {
				l.reports <- status
			}
			requests := l.current()
			select {
			case l.reports <- row.dropped:
				t.Fatalf("control: the listener of %d took the %s, so nats.go dropped nothing", len(row.queued), row.dropped)
			default:
			}
			close(release)
			taken(t, l)
			for _, status := range row.after {
				l.reports <- status
				taken(t, l)
			}
			const failedHandshakes = 5
			if len(lives) < failedHandshakes {
				t.Fatalf("control: the hook read %d lives, want one at each of the %d failed handshakes", len(lives), failedHandshakes)
			}
			for i, life := range lives[:failedHandshakes] {
				if life != requests {
					t.Fatalf("control: at failed handshake %d of %d the current life was not the request's: an earlier failed handshake ended it", i+1, failedHandshakes)
				}
			}
			if lifeCurrent(requests) {
				t.Fatalf("the %s that nats.go dropped behind a full listener ended no life, after %v: a request written before the drop is not told of its loss", row.dropped, row.after)
			}
		})
	}
}

func TestTheDrainEndsEveryDroppedLifeAndNoFailedHandshakesOne(t *testing.T) {
	t.Parallel()
	for _, bound := range []struct{ capacity, maxEvents int }{{2, 8}, {3, 8}, {4, 8}} {
		explored := 0
		exploreReports(t, bound.capacity, bound.maxEvents, modelState{}, &explored)
		if explored == 0 {
			t.Fatalf("the model explored no run on a listener of %d", bound.capacity)
		}
		t.Logf("listener of %d, up to %d reports: %d runs explored", bound.capacity, bound.maxEvents, explored)
	}
}

type modelConn int

const (
	modelUp modelConn = iota
	modelDown
	modelHandshake
)

type modelReport struct {
	status nats.Status
	drop   bool
}

type modelState struct {
	conn    modelConn
	queued  []modelReport
	reading reportReading
	life    int
	events  int
	marked  bool
	drops   []int
	path    []string
}

func (s modelState) clone() modelState {
	s.queued = slices.Clone(s.queued)
	s.reading.gapAfter = slices.Clone(s.reading.gapAfter)
	s.drops = slices.Clone(s.drops)
	s.path = slices.Clone(s.path)
	return s
}

func (s modelState) moves() []string {
	switch s.conn {
	case modelUp:
		return []string{"drop"}
	case modelDown:
		return []string{"attempt"}
	default:
		return []string{"fail", "reconnect"}
	}
}

func (s *modelState) send(move string, capacity int) {
	report := modelReport{status: nats.RECONNECTING}
	switch move {
	case "drop":
		report.drop = true
		s.drops = append(s.drops, s.life)
		s.conn = modelDown
	case "attempt":
		report.status = nats.CONNECTING
		s.conn = modelHandshake
	case "fail":
		s.conn = modelDown
	case "reconnect":
		report.status = nats.CONNECTED
		s.conn = modelUp
	}
	s.events++
	if len(s.queued) == capacity {
		s.path = append(s.path, move+" (dropped)")
		return
	}
	s.queued = append(s.queued, report)
	s.path = append(s.path, move)
}

func (s *modelState) take(capacity int, race string) string {
	report := s.queued[0]
	s.queued = s.queued[1:]
	if race != "" {
		s.send(race, capacity)
	}
	queued := len(s.queued)
	ends, _ := s.reading.take(report.status, queued, capacity)
	s.path = append(s.path, fmt.Sprintf("take %s ends=%t", report.status, ends))
	if queued >= capacity-1 {
		s.marked = true
	}
	if !s.marked && ends != report.drop {
		return fmt.Sprintf("with no place marked, a take of %s (a drop's: %t) ended the life: %t", report.status, report.drop, ends)
	}
	if ends {
		s.life++
	}
	return ""
}

func (s *modelState) caughtUp(capacity int) string {
	for len(s.queued) > 0 {
		if broken := s.take(capacity, ""); broken != "" {
			return broken
		}
	}
	for _, life := range s.drops {
		if s.life <= life {
			return fmt.Sprintf("a real drop made in life %d left that life open: the current life is %d once the drain took every report", life, s.life)
		}
	}
	return ""
}

func exploreReports(t *testing.T, capacity, maxEvents int, s modelState, explored *int) {
	t.Helper()
	end := s.clone()
	*explored++
	if broken := end.caughtUp(capacity); broken != "" {
		t.Fatalf("listener of %d: %s; the run: %s", capacity, broken, strings.Join(end.path, ", "))
	}
	if s.events < maxEvents {
		for _, move := range s.moves() {
			next := s.clone()
			next.send(move, capacity)
			exploreReports(t, capacity, maxEvents, next, explored)
		}
	}
	if len(s.queued) == 0 {
		return
	}
	races := []string{""}
	if s.events < maxEvents {
		races = append(races, s.moves()...)
	}
	for _, race := range races {
		next := s.clone()
		if broken := next.take(capacity, race); broken != "" {
			t.Fatalf("listener of %d: %s; the run: %s", capacity, broken, strings.Join(next.path, ", "))
		}
		exploreReports(t, capacity, maxEvents, next, explored)
	}
}
