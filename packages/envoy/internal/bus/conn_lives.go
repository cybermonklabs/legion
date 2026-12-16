// The lives of a NATS connection, as nats.go itself reports them (connLife), for a check that must
// not wait for nats.go's connection lock, and the status nats.go last reported the connection in,
// for a read of that status that nats.go's lock kept waiting (upWithinLockWait).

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
	// ends the drain and the watch; a room request's wait for its replies ends at it too
	// (Rooms.Request).
	reports chan nats.Status
	checks  chan reconnectRead
	quit    chan struct{}
	// states is a second listener, on every status nats.go reports the connection in (CONNECTED,
	// RECONNECTING, DISCONNECTED and CLOSED), kept apart so that a CONNECTED report ends no life. No
	// goroutine waits on it: its reports are taken only under mu (takeStates), by a read of the
	// status record, so a report nats.go has sent is either still waiting on states or already in
	// the record, and never held between the two where a read of the record cannot see it.
	states chan nats.Status

	mu sync.Mutex
	// life is closed when the current life ends; end makes the next one at once.
	life chan struct{}
	// reconnects is nats.go's count when the first window pinned life. pinned is false until a
	// window has read CONNECTED and recorded that count (pin).
	reconnects uint64
	pinned     bool
	closed     bool
	// status is the connection's status as nats.go last reported it on states, or as a read of it
	// made with nats.go's lock last found it (observed). sure is whether status is the
	// connection's status now, once the reports waiting on states are taken (takeStates): it is
	// false until such a read has answered, and from the moment a report is taken that nats.go may
	// have sent behind a report it dropped until the next such read. nats.go drops a report it has
	// no room for (notifyStatusListener, nats.go@v1.55.0 nats.go:6888), only while states is full,
	// and states stays full until its reports are taken, so reports taken off a full states may
	// have one dropped behind them; and a CONNECTED that follows a CONNECTED has a dropped report
	// between them. A dropped report cannot be told apart from the reports kept after it, so no
	// report makes status sure again: only a read with the lock does. statusTaken counts the
	// reports taken from states, so such a read begun before one was taken does not overwrite it.
	// closing is set once the bus has begun to close or drain the connection (markClosing), and
	// keeps status unsure for good: nats.go marks a connection it closes CLOSED, then flushes its
	// writer under its lock, and reports CLOSED only after that flush (close, nats.go@v1.55.0
	// nats.go:6249-6321).
	status      nats.Status
	sure        bool
	statusTaken uint64
	closing     bool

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

// connLives holds the life of every connection a window or a request follows (lifeOf), until
// nats.go closes it.
var connLives struct {
	mu sync.Mutex
	of map[*nats.Conn]*connLife
}

// lifeOf returns conn's life, following it from now on when nothing follows it yet. Registering the
// status listeners can wait for nats.go's connection lock, so a caller that must not wait for that
// lock makes it inside a bound (Bounded), as window.pinFirst does. A request's watch registers it
// as it reads the connection (watchConnection), within the bound its caller gives the request
// (watchConnectionWithin); a forward does the same before subscribing to its reply inbox
// (startStoredForward); and a client follows the connection it installs (followStatus).
// connLives' lock is not held across that registration. A life followed from here knows no status
// of its connection's until a read of it with the lock (observed).
func lifeOf(conn *nats.Conn) *connLife {
	connLives.mu.Lock()
	life := connLives.of[conn]
	connLives.mu.Unlock()
	if life != nil {
		return life
	}
	reports := conn.StatusChanged(nats.RECONNECTING, nats.DISCONNECTED, nats.CLOSED)
	states := conn.StatusChanged(nats.CONNECTED, nats.RECONNECTING, nats.DISCONNECTED, nats.CLOSED)
	connLives.mu.Lock()
	if existing := connLives.of[conn]; existing != nil {
		connLives.mu.Unlock()
		go conn.RemoveStatusListener(reports)
		go conn.RemoveStatusListener(states)
		return existing
	}
	if connLives.of == nil {
		connLives.of = map[*nats.Conn]*connLife{}
	}
	life = &connLife{conn: conn, reports: reports, states: states, checks: make(chan reconnectRead), quit: make(chan struct{}), life: make(chan struct{})}
	connLives.of[conn] = life
	connLives.mu.Unlock()
	go func() {
		life.drain()
		// The drain returns once the connection is closed, and nats.go keeps a status listener
		// registered on a closed connection until it is removed.
		conn.RemoveStatusListener(reports)
		conn.RemoveStatusListener(states)
	}()
	go life.watch(clockOwning(conn))
	return life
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

// followedLife is conn's current life when something already follows conn (lifeOf), and nil
// otherwise. It registers nothing and reads no state of nats.go's, so it never waits for nats.go's
// connection lock: a request takes it on its caller's goroutine before its send (watchedRequest).
func followedLife(conn *nats.Conn) <-chan struct{} {
	life := followed(conn)
	if life == nil {
		return nil
	}
	return life.current()
}

// followed is what follows conn (lifeOf), and nil when nothing does yet or nats.go has closed it.
// It registers nothing and reads no state of nats.go's.
func followed(conn *nats.Conn) *connLife {
	connLives.mu.Lock()
	defer connLives.mu.Unlock()
	return connLives.of[conn]
}

// followStatus follows conn (lifeOf) and records its status as a read of it with nats.go's lock
// finds it (observed), so the status record answers for conn from the client's first request on
// it (upWithinLockWait). A client calls it as it installs conn: a request made under a lock of its
// caller's can come next (connForRequest), and a record nothing has followed answers as no record
// does. A closed conn is not followed, as CurrentLife does not follow one. It waits for nats.go's
// lock, through the registration and the read, so a caller whose wait must stay bounded runs it
// within that bound (followStatusWithin).
func followStatus(conn *nats.Conn) {
	if conn.IsClosed() {
		return
	}
	life := lifeOf(conn)
	mark := life.statusMark()
	life.observed(mark, conn.Status())
}

// followStatusWithin runs followStatus until it returns or ctx ends, whichever is first; a follow
// ctx ends before goes on, on a goroutine of its own, and a request made before it is done reads
// a status read that does not answer as down.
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

// markClosing keeps conn's status record unsure from now on, once the bus has begun to close or
// drain conn: nats.go marks a connection it closes CLOSED and then flushes its writer under its
// lock before it reports CLOSED, and a drain ends in such a close, so a read the lock keeps waiting
// then reads conn down, as it did with no record. A conn nothing follows has no record to mark.
func markClosing(conn *nats.Conn) {
	life := followed(conn)
	if life == nil {
		return
	}
	life.mu.Lock()
	defer life.mu.Unlock()
	life.closing, life.sure = true, false
}

// takeStates takes every report waiting on states into the record, in the order nats.go sent
// them, counting each (statusTaken). A report taken while states was full, or a CONNECTED after a
// CONNECTED, may follow a report nats.go dropped, so the status is not sure from then until a read
// with the lock (observed). Only takeStates takes from states, so states is still full when it
// begins if nats.go found it full since the last take; a drop made during the take itself would
// need states to fill again between two of its receives, each report of which nats.go sends from a
// change of the connection's status of its own. The caller holds mu.
func (l *connLife) takeStates() {
	for {
		full := len(l.states) == cap(l.states)
		select {
		case status, open := <-l.states:
			if !open {
				return
			}
			l.statusTaken++
			if full || (status == nats.CONNECTED && l.status == nats.CONNECTED) {
				l.sure = false
			}
			l.status = status
		default:
			return
		}
	}
}

// statusMark is the count of reports taken off states (takeStates), which a read of the status
// with nats.go's lock takes before it reads (observed).
func (l *connLife) statusMark() uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.takeStates()
	return l.statusTaken
}

// observed records status, read with nats.go's lock after statusMark answered mark, as the
// connection's status, and status as sure, unless a report has been taken since mark, this call's
// own take among them, or the bus is closing the connection. nats.go sends a report under its lock
// before it changes the status (but CLOSED, which a read then finds), so a report sent before the
// read was taken by now, and is as new as the read or newer: the read then stands for nothing, and
// the record keeps what the reports say. With none, every report sent after the read is still to
// be taken, and is recorded after this.
func (l *connLife) observed(mark uint64, status nats.Status) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.takeStates()
	if l.statusTaken != mark || l.closing {
		return
	}
	l.status, l.sure = status, true
}

// reportsUp reports whether the status record says the connection is connected now, once the
// reports waiting on states are taken: its status is sure and CONNECTED. nats.go reports
// RECONNECTING under its lock before any reconnect attempt holds that lock for a dial and a
// handshake (processOpErr and ForceReconnect, nats.go@v1.55.0 nats.go:3652-3676, :2646-2680), and
// DISCONNECTED as it changes to it, so a connection nats.go is reconnecting or has lost reads
// otherwise here, without its lock; one the bus is closing or draining is never sure
// (markClosing). Like a read that answers CONNECTED, this cannot see a drop nats.go has not yet
// reported.
func (l *connLife) reportsUp() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.takeStates()
	return l.sure && l.status == nats.CONNECTED
}

// CurrentLife is the channel closed when conn's current life ends: when nats.go next reports conn
// reconnecting, disconnected or closed (connLife). A caller that takes it before it subscribes on
// conn holds a channel that a loss between the two closes too, as StartRequestStoredTo takes it
// before its inbox's subscribe. It follows conn from now on when nothing follows it yet, and that
// registration can wait for nats.go's connection lock (lifeOf). A connection nats.go has closed
// has no life left and is not followed again: CurrentLife returns a closed channel for it, so a
// caller asking again and again over a connection that is never redialled adds no listener.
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
// watch read (endReconnected), one at a time, until the connection closes. A listener removed
// while the connection is open ends its reports and not the drain, which still acts on the watch's
// reads. The reports on states are the status record's, taken under its lock (takeStates).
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
// of a clock.Ticker on c, armed once the check of the tick before it has returned. A close nats.go
// reports ends it at once (quit), not at the next tick: a connection closed between two ticks
// would otherwise keep this goroutine and its timer for up to a whole period after it, past the
// end of whatever closed it.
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

// check reads the connection itself and reports whether it is closed, which ends the following. It
// reads nats.go's reconnect count on the watch's goroutine, since the read waits for nats.go's
// connection lock, and the drain acts on that count between two reports (endReconnected). So the
// life the count is compared with is the one current when the drain acts, not one a report or a
// window's pin has replaced since the read, and no report the drain has already taken is left to
// end a life the count ended. It reads the connection's status with the lock as well (observed),
// so a status record a dropped report left unsure can be made sure again at each period, by a read
// no report raced.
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

// end ends the current life at status, nats.go's report, and starts the next, or, once the
// connection is closed, stops following it and reports true.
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
