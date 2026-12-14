// The lives of a NATS connection, as nats.go itself reports them (connLife), for a check that must
// not wait for nats.go's connection lock.

package bus

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
)

// lifeCheckEvery is how often connLife reads the connection's state itself, on a goroutine of its
// own: to stop following a connection nats.go closed without reporting it, and to end a life whose
// report nats.go dropped (connLife.check). The period runs on the clock of the client that owns the
// connection as it is first followed (WithClock, clockOwning), and on the wall clock for a
// connection no client owns, so a row whose client's clock it never moves keeps the watch quiet and
// drives the check itself.
const lifeCheckEvery = 10 * time.Second

// connLife follows one NATS connection through its lives. A life ends when nats.go reports the
// connection reconnecting, disconnected or closed, which it does from inside its own status change
// (changeConnStatus sends to a status listener under its connection lock, before it starts any
// reconnect attempt), and not from its callback goroutine, where the client hears of the same
// events behind any callback queued before them. A goroutine of the listener's own (drain) takes
// each report and ends the current life at once, so a check of whether a life has ended
// (window.current) takes no lock nats.go holds and waits for nothing.
//
// nats.go sends a report to a listener only when its channel has room, and drops the report
// otherwise; it removes a listener only once that listener's channel is closed (nats.go@v1.55.0
// sendStatusEvent and notifyStatusListener, nats.go:6877-6900). The channel holds ten reports
// (StatusChanged) and the drain does nothing but take them, so it normally has room. The listener
// stays registered while the connection is open, so a report nats.go dropped is followed by the
// reports the full channel held, each of which the drain takes after the drop. The watch is the
// check that does not count on them: the first window pinned in a life records nats.go's reconnect
// count after it has read CONNECTED. A later count means that connection has reconnected in that
// pinned life, whether the drain took the report or not, so the life ends. A new window then records
// the count of the new life. The watch holds no window lock while it reads nats.go, and hands the
// count it read to the drain, which ends a life at it only between two reports (check).
type connLife struct {
	conn *nats.Conn
	// reports is the listener the drain takes nats.go's reports from, and checks carries the
	// watch's reads of the reconnect count to the drain. quit closes when the connection closes, and
	// ends the drain.
	reports     chan nats.Status
	checks      chan reconnectRead
	ctx         context.Context
	cancel      context.CancelFunc
	watched     chan struct{}
	quit        chan struct{}
	work        *connectionWork
	retiring    int
	workChanged chan struct{}
	detached    bool

	mu sync.Mutex
	// life is closed when the current life ends; end makes the next one at once.
	life chan struct{}
	// reconnects is nats.go's count when the first window pinned life. pinned is false until a
	// window has read CONNECTED and recorded that count (pin).
	reconnects uint64
	pinned     bool
	closed     bool

	// checkRead, when set, runs once check has read nats.go's reconnect count and before the drain
	// acts on it. It is nil outside the row that ends the life and pins the next one in that gap.
	checkRead atomic.Pointer[func()]
	// reportTaken, when set, runs when the drain has taken a report of nats.go's and before it ends
	// the life at that report. It is nil outside the row that holds the end of a lost connection's
	// life (BeforeReportEndsLife, export_test.go). Its cost in production is one atomic load for
	// each status report nats.go sends, which comes only on a change of the connection's status.
	reportTaken atomic.Pointer[func()]
}

// reconnectRead is the reconnect count check read, and the channel the drain closes once it has
// acted on that count.
type reconnectRead struct {
	reconnects uint64
	acted      chan struct{}
}

// Retired work can outlive close, so its connection stays registered until that
// work and both status observers have actually finished.
var connLives struct {
	mu      sync.Mutex
	of      map[*nats.Conn]*connLife
	inserts int
}

func lifeOf(conn *nats.Conn) *connLife {
	connLives.mu.Lock()
	if life := connLives.of[conn]; life != nil {
		connLives.mu.Unlock()
		return life
	}
	// Listener registration uses only local SDK state, so first callers share it.
	reports := conn.StatusChanged(nats.RECONNECTING, nats.DISCONNECTED, nats.CLOSED)
	ctx, cancel := context.WithCancel(context.Background())
	life := &connLife{conn: conn, reports: reports, checks: make(chan reconnectRead),
		quit: make(chan struct{}), life: make(chan struct{}), ctx: ctx, cancel: cancel, watched: make(chan struct{})}
	if connLives.of == nil {
		connLives.of = make(map[*nats.Conn]*connLife)
	}
	connLives.of[conn] = life
	connLives.inserts++
	rebaseConnLives()
	connLives.mu.Unlock()
	go func() {
		defer close(life.watched)
		life.watch(clockOwning(conn))
	}()
	go func() {
		life.drain()
		conn.RemoveStatusListener(reports)
		<-life.watched
		life.mu.Lock()
		life.detached = true
		life.mu.Unlock()
		for {
			life.joinWork()
			connLives.mu.Lock()
			life.mu.Lock()
			if life.work != nil {
				life.mu.Unlock()
				connLives.mu.Unlock()
				continue
			}
			if connLives.of[conn] == life {
				delete(connLives.of, conn)
				rebaseConnLives()
			}
			life.mu.Unlock()
			connLives.mu.Unlock()
			return
		}
	}()
	return life
}

func rebaseConnLives() {
	if len(connLives.of) == 0 {
		connLives.of, connLives.inserts = nil, 0
	} else if connLives.inserts-len(connLives.of) > len(connLives.of) {
		fresh := make(map[*nats.Conn]*connLife, len(connLives.of))
		for conn, life := range connLives.of {
			fresh[conn] = life
		}
		connLives.of, connLives.inserts = fresh, len(fresh)
	}
}

type connectionWork struct {
	life     *connLife
	next     *connectionWork
	retiring bool
	finished bool
}

// Completed callers must not accumulate cleanup history while a native child
// is still running; active requests and watches remain concurrent.
func (l *connLife) beginWork(ctx context.Context) (*connectionWork, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		connLives.mu.Lock()
		l = l.workOwnerLocked()
		l.mu.Lock()
		if l.retiring == 0 {
			work := &connectionWork{life: l, next: l.work}
			l.work = work
			l.mu.Unlock()
			connLives.mu.Unlock()
			return work, nil
		}
		changed := l.workChangedLocked()
		l.mu.Unlock()
		connLives.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-changed:
		}
	}
}

func (l *connLife) retiringWork() *connectionWork {
	connLives.mu.Lock()
	defer connLives.mu.Unlock()
	l = l.workOwnerLocked()
	l.mu.Lock()
	defer l.mu.Unlock()
	work := &connectionWork{life: l, next: l.work, retiring: true}
	l.work = work
	l.retiring++
	return work
}

func (l *connLife) workOwnerLocked() *connLife {
	if existing := connLives.of[l.conn]; existing != nil {
		return existing
	}
	if connLives.of == nil {
		connLives.of = make(map[*nats.Conn]*connLife)
	}
	connLives.of[l.conn] = l
	connLives.inserts++
	rebaseConnLives()
	return l
}

func (w *connectionWork) retire() {
	w.life.mu.Lock()
	defer w.life.mu.Unlock()
	if !w.finished && !w.retiring {
		w.retiring = true
		w.life.retiring++
	}
}

func (w *connectionWork) finish() {
	l := w.life
	connLives.mu.Lock()
	defer connLives.mu.Unlock()
	l.mu.Lock()
	defer l.mu.Unlock()
	if w.finished {
		return
	}
	w.finished = true
	for at := &l.work; *at != nil; at = &(*at).next {
		if *at == w {
			*at = w.next
			w.next = nil
			if w.retiring {
				l.retiring--
			}
			if l.workChanged != nil {
				close(l.workChanged)
				l.workChanged = nil
			}
			if l.detached && l.work == nil && connLives.of[l.conn] == l {
				delete(connLives.of, l.conn)
				rebaseConnLives()
			}
			return
		}
	}
}

func (l *connLife) workChangedLocked() <-chan struct{} {
	if l.workChanged == nil {
		l.workChanged = make(chan struct{})
	}
	return l.workChanged
}

func (l *connLife) joinWork() {
	for {
		l.mu.Lock()
		if l.work == nil {
			l.mu.Unlock()
			return
		}
		changed := l.workChangedLocked()
		l.mu.Unlock()
		<-changed
	}
}

// pinIf records reconnects for ch's life only while ch is still current and unpinned. pinFirst
// takes ch before it reads the connection as CONNECTED, so a drop between those reads closes ch and
// refuses the pin rather than letting it cross the reconnect.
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

// current is the channel closed when the connection's current life ends.
func (l *connLife) current() <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.life
}

// CurrentLife returns a closed channel for an already closed connection so
// repeated stale-handle checks do not create status observers.
func CurrentLife(conn *nats.Conn) <-chan struct{} {
	if conn.IsClosed() {
		return endedLife
	}
	return lifeOf(conn).current()
}

// endedLife is the life CurrentLife returns for a closed connection: closed from the start.
var endedLife = func() <-chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}()

// lifeCurrent reports whether life, a channel current returned, is still open: nats.go has
// reported its connection neither reconnecting, disconnected nor closed since. It takes no lock
// nats.go holds.
func lifeCurrent(life <-chan struct{}) bool {
	select {
	case <-life:
		return false
	default:
		return true
	}
}

// drain takes each report on reports and ends the current life at it, and acts on each count the
// watch read (endReconnected), one at a time, until the connection closes. A listener removed while
// the connection is open ends the reports and not the drain, which still acts on the watch's reads.
func (l *connLife) drain() {
	reports := l.reports
	for {
		select {
		case <-l.quit:
			return
		case status, open := <-reports:
			if !open {
				reports = nil
				continue
			}
			if taken := l.reportTaken.Load(); taken != nil {
				(*taken)()
			}
			if l.end(status) {
				return
			}
		case read := <-l.checks:
			l.endReconnected(read.reconnects)
			close(read.acted)
		}
	}
}

// endReconnected ends the current life when the first window pinned in it read a reconnect count
// below reconnects, the count the watch read: nats.go reconnected in that life. The drain calls it
// between two reports. A report still waiting in the listener ends the current life when the drain
// takes it, so the life is left to that report: ending it here as well would leave the report to
// end the next life, which a window may have pinned on the reconnected connection by then.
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

// watch runs check every lifeCheckEvery on c until the connection is closed: each period is a tick
// of a clock.Ticker on c, armed once the check of the tick before it has returned.
func (l *connLife) watch(c clock.Clock) {
	// A close preceding listener registration has no later report to wake us.
	state, err := l.conn.ConnectionStateWithContext(l.ctx)
	if err != nil {
		return
	}
	if state.Status == nats.CLOSED {
		l.end(nats.CLOSED)
		return
	}
	ticks := clock.NewTicker(c, lifeCheckEvery, false)
	defer ticks.Stop()
	for {
		select {
		case <-l.quit:
			return
		case <-ticks.C():
		}
		ticks.Took()
		if l.check() {
			return
		}
		ticks.Next()
	}
}

// check reads the connection itself and reports whether it is closed, which ends the following. It
// reads nats.go's reconnect count on the watch's goroutine, since the read waits for nats.go's
// connection lock, and the drain acts on that count between two reports (endReconnected). So the
// life the count is compared with is the one current when the drain acts, not one a report or a
// window's pin has replaced since the read, and no report the drain has already taken is left to
// end a life the count ended.
func (l *connLife) check() (closed bool) {
	ctx := l.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	state, err := l.conn.ConnectionStateWithContext(ctx)
	if err != nil {
		return true
	}
	if state.Status == nats.CLOSED {
		l.end(nats.CLOSED)
		return true
	}
	read := reconnectRead{reconnects: state.Reconnects, acted: make(chan struct{})}
	if hook := l.checkRead.Load(); hook != nil {
		(*hook)()
	}
	select {
	case l.checks <- read:
		select {
		case <-read.acted:
		case <-l.quit:
			return true
		}
		return false
	case <-l.quit:
		return true
	}
}

// end ends the current life at status, nats.go's report, and starts the next, or, once the
// connection is closed, stops following it and reports true.
func (l *connLife) end(status nats.Status) bool {
	l.mu.Lock()
	closed := status == nats.CLOSED
	if closed && !l.closed {
		l.closed = true
		close(l.quit)
		if l.cancel != nil {
			l.cancel()
		}
	}
	l.endLocked()
	l.mu.Unlock()
	return closed
}

// endLocked closes the current life and makes the next, unless the connection is closed.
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
