package bus

import (
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

// handBuiltLife is a life built by hand, with no connection, whose listener holds capacity reports
// and whose drain runs until the row ends: the drain reads no connection, only the reports the row
// puts in its listener (reportReading).
func handBuiltLife(t *testing.T, capacity int) *connLife {
	t.Helper()
	l := &connLife{reports: make(chan nats.Status, capacity), checks: make(chan reconnectRead), quit: make(chan struct{}), life: make(chan struct{})}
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

// A drain that fell so far behind that nats.go dropped a report reads no RECONNECTING as a failed
// handshake's across the place the report is missing from. Here the dropped report is the CONNECTED
// of the handshake that succeeded: the drain is held at the drop's RECONNECTING while the listener
// fills with four failed attempts and the CONNECTING of the one that succeeds, and nats.go's
// CONNECTED finds no room. The next drop of the reconnected connection is a RECONNECTING that the
// drain takes right after that CONNECTING. It must end the life at once: a drain that read it as the
// handshake's would keep the life past a real drop, and a request lost there would wait out its
// deadline instead of failing at the drop.
//
// The listener holds nine reports here, one fewer than nats.go's ten, so the five reports of the
// attempts that follow the drop fill it with the CONNECTING last; the drain reads the channel's
// capacity and not a number of its own.
//
// The controls are the CONNECTED that does not fit, which fails the row unless the listener was
// full, and the life after the drop: the hold records it at the first failed handshake's
// RECONNECTING, before the drain acts on that report, and the row fails unless it is still the
// current life once the drain has taken every queued report, so the failed attempts kept it. The
// negative control is a drain that marks no place a report may be missing from: the life outlives
// the drop.
func TestADrainBehindADroppedConnectedEndsTheLifeAtTheNextDrop(t *testing.T) {
	t.Parallel()
	const capacity = 9
	l := handBuiltLife(t, capacity)
	release := make(chan struct{})
	held := make(chan struct{})
	calls := 0
	// afterDrop is the life current at the hook's second call, set on the drain's goroutine and read
	// once taken has had the drain act on a read after it.
	var afterDrop <-chan struct{}
	hold := func() {
		calls++
		switch calls {
		case 1:
			close(held)
			<-release
		case 2:
			afterDrop = l.current()
		}
	}
	l.reportTaken.Store(&hold)
	l.reports <- nats.RECONNECTING
	testwait.Receive(t, "the drain to hold at the drop's RECONNECTING", held)
	queued := []nats.Status{
		nats.CONNECTING, nats.RECONNECTING, nats.CONNECTING, nats.RECONNECTING,
		nats.CONNECTING, nats.RECONNECTING, nats.CONNECTING, nats.RECONNECTING,
		nats.CONNECTING,
	}
	for _, status := range queued {
		l.reports <- status
	}
	select {
	case l.reports <- nats.CONNECTED:
		t.Fatalf("control: the listener of %d took a CONNECTED behind %d queued reports, so no report was dropped", capacity, len(queued))
	default:
	}
	close(release)
	taken(t, l)
	if afterDrop == nil || l.current() != afterDrop {
		t.Fatal("control: the life current after the drop is not the current life once the drain took the failed attempts' reports: one of them ended it")
	}
	if ended := report(t, l, nats.RECONNECTING); !ended {
		t.Fatalf("the drop after a reconnect whose CONNECTED nats.go dropped ended no life: the drain read its RECONNECTING, taken right after the CONNECTING %d reports behind, as a failed handshake's", len(queued))
	}
}

// A drop whose own RECONNECTING nats.go dropped, because the drain fell a whole listener behind,
// still ends the life at the next report: the next attempt's CONNECTING, the first report after the
// place the drop's report is missing from. The drain is held at a failed handshake's RECONNECTING
// while four attempts fail and a fifth succeeds, eight reports that fill a listener of eight; the
// connection then drops again, and nats.go's RECONNECTING for that drop finds no room. The next
// attempt fails, CONNECTING then RECONNECTING. A drain that read that RECONNECTING as the failed
// handshake's, as it may when no report is missing, would keep the life the drop cut, and a request
// lost there would wait for a slower path to see the loss. main's listener, which took no CONNECTING
// or CONNECTED, had room for the drop's report.
//
// The control is the RECONNECTING that does not fit: the row fails unless the listener was full.
// The negative control is a drain that ends the life across a marked place only at a RECONNECTING
// after no CONNECTING: the life outlives the drop.
func TestADroppedDropBehindAFullListenerEndsTheLifeAtTheNextFailedHandshake(t *testing.T) {
	t.Parallel()
	const capacity = 8
	l := handBuiltLife(t, capacity)
	report(t, l, nats.RECONNECTING)
	release, held := make(chan struct{}), make(chan struct{})
	first := true
	hold := func() {
		if first {
			first = false
			close(held)
			<-release
		}
	}
	l.reportTaken.Store(&hold)
	l.reports <- nats.CONNECTING
	l.reports <- nats.RECONNECTING
	testwait.Receive(t, "the drain to hold at a failed handshake's RECONNECTING", held)
	queued := []nats.Status{
		nats.CONNECTING, nats.RECONNECTING, nats.CONNECTING, nats.RECONNECTING,
		nats.CONNECTING, nats.RECONNECTING, nats.CONNECTING, nats.CONNECTED,
	}
	for _, status := range queued {
		l.reports <- status
	}
	select {
	case l.reports <- nats.RECONNECTING:
		t.Fatalf("control: the listener of %d took the second drop's RECONNECTING behind %d queued reports, so no report was dropped", capacity, len(queued))
	default:
	}
	close(release)
	taken(t, l)
	if ended := report(t, l, nats.CONNECTING, nats.RECONNECTING); !ended {
		t.Fatal("the drop whose RECONNECTING nats.go dropped ended no life: the drain read the next failed handshake's RECONNECTING as one with no report missing before it")
	}
}
