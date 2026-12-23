package bus

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
)

const lifeCheckEvery = 10 * time.Second

type connLife struct {
	conn    *nats.Conn
	reports chan nats.Status
	checks  chan reconnectRead
	settles chan chan struct{}
	quit    chan struct{}
	states  chan nats.Status

	mu           sync.Mutex
	life         chan struct{}
	reconnects   uint64
	pinned       bool
	closed       bool
	status       nats.Status
	sure         bool
	statusTaken  uint64
	closing      bool
	stateReading reportReading

	checkRead   atomic.Pointer[func()]
	reportTaken atomic.Pointer[func()]
	follows     uint64
}

type reconnectRead struct {
	reconnects uint64
	acted      chan struct{}
}

var connLives struct {
	mu sync.Mutex
	of map[*nats.Conn]*connLife
}

func lifeOf(conn *nats.Conn) *connLife {
	connLives.mu.Lock()
	life := connLives.of[conn]
	if life != nil {
		life.follows++
	}
	connLives.mu.Unlock()
	if life != nil {
		return life
	}
	reports := conn.StatusChanged(nats.CONNECTING, nats.CONNECTED, nats.RECONNECTING, nats.DISCONNECTED, nats.CLOSED)
	states := conn.StatusChanged(nats.CONNECTING, nats.CONNECTED, nats.RECONNECTING, nats.DISCONNECTED, nats.CLOSED)
	connLives.mu.Lock()
	if existing := connLives.of[conn]; existing != nil {
		existing.follows++
		connLives.mu.Unlock()
		go conn.RemoveStatusListener(reports)
		go conn.RemoveStatusListener(states)
		return existing
	}
	if connLives.of == nil {
		connLives.of = map[*nats.Conn]*connLife{}
	}
	life = &connLife{conn: conn, reports: reports, states: states, checks: make(chan reconnectRead), settles: make(chan chan struct{}), quit: make(chan struct{}), life: make(chan struct{}), follows: 1}
	connLives.of[conn] = life
	connLives.mu.Unlock()
	go func() {
		life.drain()
		conn.RemoveStatusListener(reports)
		conn.RemoveStatusListener(states)
	}()
	go life.watch(clockOwning(conn))
	return life
}

func (l *connLife) pinIf(ch <-chan struct{}, reconnects uint64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.life != ch {
		return false
	}
	select {
	case <-ch:
		return false
	default:
	}
	if !l.pinned {
		l.reconnects, l.pinned = reconnects, true
	}
	return true
}

func (l *connLife) current() <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.life
}

func followedLife(conn *nats.Conn) <-chan struct{} {
	life := followed(conn)
	if life == nil {
		return nil
	}
	return life.settled()
}

func followed(conn *nats.Conn) *connLife {
	connLives.mu.Lock()
	defer connLives.mu.Unlock()
	return connLives.of[conn]
}

func followStatus(conn *nats.Conn) {
	if conn.IsClosed() {
		return
	}
	life := lifeOf(conn)
	mark := life.statusMark()
	life.observed(mark, conn.Status())
}

func followStatusWithin(ctx context.Context, conn *nats.Conn) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		followStatus(conn)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

func markClosing(conn *nats.Conn) {
	life := followed(conn)
	if life == nil {
		return
	}
	life.mu.Lock()
	defer life.mu.Unlock()
	life.closing, life.sure = true, false
}

func (l *connLife) takeStates() {
	for {
		select {
		case status, open := <-l.states:
			if !open {
				return
			}
			_, gap := l.stateReading.take(status, len(l.states), cap(l.states))
			l.statusTaken++
			l.status, l.sure = status, !gap && !l.closing
		default:
			return
		}
	}
}

func (l *connLife) statusMark() uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.takeStates()
	return l.statusTaken
}

func (l *connLife) observed(mark uint64, status nats.Status) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.takeStates()
	if l.statusTaken != mark || l.closing {
		return
	}
	l.status, l.sure = status, true
}

func (l *connLife) reportsUp() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.takeStates()
	return l.sure && l.status == nats.CONNECTED
}

// CurrentLife is the channel closed when conn's current life ends: when nats.go next reports conn
// reconnecting, disconnected or closed, except the reconnecting of a reconnect attempt whose
// handshake failed (connLife). It is the life connLife.settled takes. A caller that takes it
// before it subscribes on conn holds a channel that a loss between the two closes too, as
// StartRequestStoredTo takes it before its inbox's subscribe. It follows conn from now on when
// nothing follows it yet, and that registration can wait for nats.go's connection lock (lifeOf). A
// connection nats.go has closed has no life left and is not followed again: CurrentLife returns a
// closed channel for it, so a caller asking again and again over a connection that is never
// redialled adds no listener.
func CurrentLife(conn *nats.Conn) <-chan struct{} {
	if conn.IsClosed() {
		return endedLife
	}
	return lifeOf(conn).settled()
}

var endedLife = func() <-chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}()

func lifeCurrent(life <-chan struct{}) bool {
	select {
	case <-life:
		return false
	default:
		return true
	}
}

func (l *connLife) drain() {
	reports := l.reports
	var reading reportReading
	for {
		select {
		case <-l.quit:
			return
		case status, open := <-reports:
			if !open {
				reports = nil
				continue
			}
			if l.takeReport(&reading, status, reports) {
				return
			}
		case read := <-l.checks:
			l.endReconnected(read.reconnects)
			close(read.acted)
		case taken := <-l.settles:
			// Only the drain takes from reports, so each report queued now is there to take.
			closed := false
			for range len(reports) {
				if closed = l.takeReport(&reading, <-reports, reports); closed {
					break
				}
			}
			close(taken)
			if closed {
				return
			}
		}
	}
}

// takeReport is the drain's reading of status, the next report it took from reports: it ends the
// current life at a report that ends one (reportReading.take), and reports true once the connection
// is closed, which ends the drain.
func (l *connLife) takeReport(reading *reportReading, status nats.Status, reports chan nats.Status) (closed bool) {
	endsLife, _ := reading.take(status, len(reports), cap(reports))
	if status != nats.CONNECTING && status != nats.CONNECTED {
		if taken := l.reportTaken.Load(); taken != nil {
			(*taken)()
		}
	}
	if !endsLife {
		return false
	}
	return l.end(status)
}

// settle returns once the drain has taken every report nats.go had sent its listener when settle
// was called, and ended the life at each that ends one, or once the connection is closed. nats.go
// reports a drop under its connection lock before it reconnects, and counts the reconnect under
// that lock, so by the time anything reads the connection reconnected, or reads the count the
// reconnect moved, the report of the drop is queued, or, when nats.go's listener was full, a place
// in the queue the drain reads as a gap and ends the life at (reportReading). A drain the machine
// schedules late can still hold that then, and a life taken in that lag is the one that report is
// to end, which would end what went out on the connection that came back. So each taker of a life
// for what it sends next takes it once settle has returned (settled); a taker that reads the
// reconnect count reads it before settle (watchUnowned, pinFirst), so no reconnect the count has
// seen leaves its drop's report to end the life taken after it. It waits for the drain's
// goroutine, which serves it between two reports and holds no lock of nats.go's, and costs a taker
// one hand-off to that goroutine.
func (l *connLife) settle() {
	taken := make(chan struct{})
	select {
	case l.settles <- taken:
		<-taken
	case <-l.quit:
	}
}

// settled is the connection's current life once the drain has taken every report nats.go had sent
// when settled was called (settle): a life no drop nats.go has already reported ends.
func (l *connLife) settled() <-chan struct{} {
	l.settle()
	return l.current()
}

type reportReading struct {
	taken      uint64
	connecting uint64
	gapAfter   []uint64
}

func (r *reportReading) take(status nats.Status, queued, capacity int) (ends, gap bool) {
	r.taken++
	n := r.taken
	gapBefore := slices.Contains(r.gapAfter, n-1)
	afterConnecting := r.connecting != 0 && r.connecting == n-1 && !gapBefore
	r.connecting = 0
	r.gapAfter = slices.DeleteFunc(r.gapAfter, func(after uint64) bool { return after < n })
	if capacity > 0 && queued >= capacity-1 {
		for after := n + uint64(capacity) - 1; after <= n+uint64(queued); after++ {
			r.gapAfter = append(r.gapAfter, after)
		}
	}
	ends = true
	switch status {
	case nats.CONNECTING:
		r.connecting = n
		ends = false
	case nats.CONNECTED:
		ends = false
	case nats.RECONNECTING:
		ends = !afterConnecting
	}
	gap = gapBefore || slices.Contains(r.gapAfter, n)
	return ends || slices.Contains(r.gapAfter, n), gap
}

func (l *connLife) endReconnected(reconnects uint64) {
	if len(l.reports) > 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.pinned && reconnects > l.reconnects {
		l.endLocked()
	}
}

func (l *connLife) watch(c clock.Clock) {
	ticks := clock.NewTicker(c, lifeCheckEvery, false)
	defer ticks.Stop()
	for {
		select {
		case <-ticks.C():
		case <-l.quit:
			return
		}
		ticks.Took()
		if l.check() {
			return
		}
		ticks.Next()
	}
}

func (l *connLife) check() (closed bool) {
	if l.conn.IsClosed() {
		l.end(nats.CLOSED)
		return true
	}
	mark := l.statusMark()
	l.observed(mark, l.conn.Status())
	read := reconnectRead{reconnects: l.conn.Stats().Reconnects, acted: make(chan struct{})}
	if hook := l.checkRead.Load(); hook != nil {
		(*hook)()
	}
	select {
	case l.checks <- read:
		<-read.acted
		return false
	case <-l.quit:
		return true
	}
}

func (l *connLife) end(status nats.Status) bool {
	l.mu.Lock()
	closed := status == nats.CLOSED
	if closed && !l.closed {
		l.closed = true
		close(l.quit)
	}
	l.endLocked()
	l.mu.Unlock()
	if closed {
		connLives.mu.Lock()
		if connLives.of[l.conn] == l {
			delete(connLives.of, l.conn)
		}
		connLives.mu.Unlock()
	}
	return closed
}

func (l *connLife) endLocked() {
	select {
	case <-l.life:
	default:
		close(l.life)
	}
	if !l.closed {
		l.life = make(chan struct{})
		l.pinned = false
	}
}
