package bus

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

// handBuiltLife is a life built by hand, with no connection, whose listener holds capacity reports
// and whose drain runs until the row ends: the drain reads no connection, only the reports the row
// puts in its listener (reportReading).
func handBuiltLife(t *testing.T, capacity int) *connLife {
	t.Helper()
	l := &connLife{reports: make(chan nats.Status, capacity), checks: make(chan reconnectRead), settles: make(chan chan struct{}), quit: make(chan struct{}), life: make(chan struct{})}
	go l.drain()
	t.Cleanup(func() { l.end(nats.CLOSED) })
	return l
}

// taken waits until the drain has taken every report in l's listener and acted on the last one: it
// waits for the listener to be empty, then hands the drain a read of the reconnect count. The drain
// acts on one thing at a time, so once it has acted on that read it has acted on the report it took
// before it. The life is not pinned, so the read itself ends no life (endReconnected).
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

// report puts each of statuses in l's listener, one at a time, each taken before the next is put
// there, and answers whether the life current before the first one has ended.
func report(t *testing.T, l *connLife, statuses ...nats.Status) (ended bool) {
	t.Helper()
	life := l.current()
	for _, status := range statuses {
		l.reports <- status
		taken(t, l)
	}
	return !lifeCurrent(life)
}

// The RECONNECTING nats.go reports when a reconnect attempt's handshake fails ends no life: no
// request was written on that attempt, so none is cut off. A drain that takes it after the next
// attempt succeeded ended the life a request on the reconnected connection took, and that request
// answered ErrRequestLostWithConnection with its connection up. Every other drop still ends the life
// at once, the RECONNECTING whose CONNECTING nats.go dropped among them (reportReading says why).
//
// Each order is nats.go's for that case (nats.go@v1.55.0): a drop of a connected connection is a
// RECONNECTING (processOpErr), each reconnect attempt that reaches the server reports CONNECTING
// (processConnectInit), and then CONNECTED when its handshake succeeds or RECONNECTING when it
// fails (doReconnect).
//
// The negative control is a drain that ends the life at every RECONNECTING, as main's did: the
// failed handshake's rows end the life.
func TestAFailedHandshakesReconnectingEndsNoLife(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// before are the reports taken before the life the row reads, and then the row's own.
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

// A drain that fell a whole listener behind nats.go, so that nats.go dropped a report, ends the life
// a request on the reconnected connection took at the place the report is missing from, whatever
// comes after it: the missing report can be a drop's. The drain is held at a failed handshake's
// RECONNECTING while further attempts fill the listener, a request takes the current life, and the
// next report finds no room. Each row's reports are in nats.go's order (nats.go@v1.55.0): an attempt
// reports CONNECTING (processConnectInit), then RECONNECTING when its handshake fails or CONNECTED
// when it succeeds (doReconnect), and a drop of a connected connection reports RECONNECTING
// (processOpErr). While the server stays down nats.go's dials fail and it reports nothing at all
// (:3565-3575).
//
// The controls are the report that does not fit, which fails a row unless the listener was full,
// and the life the hook reads at each failed handshake's RECONNECTING before the drain acts on it:
// each must be the request's life, so no failed handshake ended it. The negative controls are the
// head's two earlier rules: one that reads a marked place only between a CONNECTING and the
// RECONNECTING after it fails every row, and one that ends the life only at the first report after
// the marked place fails the row where the server stays down.
func TestADrainBehindAFullListenerEndsTheLifeOfAnyDropItMayHaveMissed(t *testing.T) {
	t.Parallel()
	fiveAttempts := []nats.Status{
		nats.CONNECTING, nats.RECONNECTING, nats.CONNECTING, nats.RECONNECTING,
		nats.CONNECTING, nats.RECONNECTING, nats.CONNECTING, nats.RECONNECTING,
		nats.CONNECTING, nats.CONNECTED,
	}
	for _, row := range []struct {
		name string
		// queued fill the listener while the drain is held; dropped is the report that finds no
		// room; after are nats.go's reports once the drain has caught up.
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
			report(t, l, nats.RECONNECTING) // an earlier drop, taken
			release, held := make(chan struct{}), make(chan struct{})
			// lives are the lives the hook reads, on the drain's goroutine, before the drain acts on
			// each report it runs at; read once taken has had the drain act on a read after them.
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
			// The held RECONNECTING and the four queued ones are failed handshakes.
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

// The drain's rule (reportReading.take) holds for every order nats.go can make its reports in, on a
// small listener, with nats.go dropping each report that finds the listener full. The model's
// nats.go is up, down or in a handshake: up to down is a drop (RECONNECTING), down to a handshake an
// attempt (CONNECTING), a handshake to down a failed handshake (RECONNECTING) and a handshake to up a
// reconnect (CONNECTED). A dial that fails reports nothing, so nats.go can stop reporting at any
// point. Every interleaving of those reports with the drain's takes is explored, a report sent
// between a take's receive and its read of what is left queued included, up to maxEvents reports.
// Two things must hold:
//   - every real drop ends the life current when nats.go made it, the latest life a request written
//     before the drop can hold, by the time the drain has taken every report;
//   - while no take has seen the listener a whole channel behind (no place marked), a take ends the
//     life exactly at a drop's RECONNECTING: never at a CONNECTING, a CONNECTED or a failed
//     handshake's RECONNECTING.
//
// The negative controls are main's rule (every RECONNECTING ends the life), which breaks the second,
// and the head's two earlier rules, which break the first.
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

// modelConn is the model nats.go's state.
type modelConn int

const (
	modelUp modelConn = iota
	modelDown
	modelHandshake
)

// modelReport is a report the model nats.go sends, with whether it is a real drop's.
type modelReport struct {
	status nats.Status
	drop   bool
}

// modelState is one point of a run of the model: nats.go's state, the listener's queued reports, the
// drain's reading and life, and the life current at each real drop so far.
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

// moves are the reports the model nats.go can send next.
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

// send makes nats.go's move and sends its report, which a full listener drops.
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

// take has the drain take the first queued report, with race, when not empty, sent between its
// receive and its read of what is left queued, and reports a broken rule.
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

// caughtUp has the drain take every queued report with nothing more sent, and reports a broken rule.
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

// exploreReports walks every run from s and fails t at the first that breaks the drain's rule.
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
