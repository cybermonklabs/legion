// The lives of a NATS connection, as nats.go itself reports them (connLife), for a check that must
// not wait for nats.go's connection lock, and the status nats.go last reported the connection in,
// for a read of that status that nats.go's lock kept waiting (upWithinLockWait).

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
// events behind any callback queued before them. The RECONNECTING of a reconnect attempt whose
// handshake failed ends none (reportReading). A goroutine of the listener's own (drain) takes each
// report and ends the current life at once, so a check of whether a life has ended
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
	// watch's reads of the reconnect count to the drain. settles carries a taker's ask that the
	// drain take every report already queued before the taker takes its life (settle). quit
	// closes when the connection closes, and ends the drain and the watch; a room request's wait for
	// its replies ends at it too (Rooms.Request).
	reports chan nats.Status
	checks  chan reconnectRead
	settles chan chan struct{}
	quit    chan struct{}
	// states is a second listener, on the same statuses, which the status record is taken from
	// (takeStates). No goroutine waits on it: its reports are taken only under mu, by a read of the
	// record, so a report nats.go has sent is either still on it or already in the record, and
	// never held between the two where a read of the record cannot see it. A report handed to the
	// drain's listener is not: Go gives it straight to the drain, which records nothing until its
	// goroutine runs, which on a loaded machine is exactly when a read needs the record.
	states chan nats.Status

	mu sync.Mutex
	// life is closed when the current life ends; end makes the next one at once.
	life chan struct{}
	// reconnects is nats.go's count when the first window pinned life. pinned is false until a
	// window has read CONNECTED and recorded that count (pin).
	reconnects uint64
	pinned     bool
	closed     bool
	// status is the connection's status as nats.go last reported it on states (takeStates), or as a
	// read of it made with nats.go's lock last found it (observed). sure is whether status is the
	// connection's status now, once the reports waiting on states are taken: it is false until one
	// of those two has answered, and at a report nats.go may have dropped a report next to, until a
	// read with the lock or a later report with no such gap next to it, which is newer than the one
	// dropped. stateReading reads that gap as the drain's reading reads the report that ends a life
	// (reportReading): nats.go drops a report its listener has no room for, so a report taken while
	// the listener was full may have one dropped behind it, and a dropped report cannot be told
	// apart from the reports kept after it. statusTaken counts the reports taken
	// from states, so a read with the lock begun before one was taken does not overwrite it.
	// closing is set once the bus has begun to close or drain the connection (markClosing), and
	// keeps status unsure for good: nats.go marks a connection it closes CLOSED, then flushes its
	// writer under its lock, and reports CLOSED only after that flush (close, nats.go@v1.55.0
	// nats.go:6249-6321).
	status       nats.Status
	sure         bool
	statusTaken  uint64
	closing      bool
	stateReading reportReading

	// checkRead, when set, runs once check has read nats.go's reconnect count and before the drain
	// acts on it. It is nil outside the row that ends the life and pins the next one in that gap.
	checkRead atomic.Pointer[func()]
	// reportTaken, when set, runs when the drain has taken a RECONNECTING, DISCONNECTED or CLOSED
	// report of nats.go's, and before it ends the life at that report or, for a failed handshake's
	// RECONNECTING, keeps it. It runs at no CONNECTING or CONNECTED, which end the life only when
	// nats.go may have dropped a report right after them (reportReading). It is nil outside the rows
	// that hold the drain at such a report (BeforeReportEndsLife, export_test.go). Its cost in
	// production is one atomic load for each such report, which comes only on a change of the
	// connection's status.
	reportTaken atomic.Pointer[func()]
	// follows counts the calls of lifeOf that returned this life, the one that made it among them.
	// connLives' lock guards it, and lifeOf counts under that lock, which it takes anyway, so it
	// costs no lock of its own. Nothing outside a test reads it: a row reads it to know that nothing
	// but the client's own install followed a connection before a call of the row's (followsOf).
	follows uint64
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
// status listener can wait for nats.go's connection lock, so a caller that must not wait for that
// lock makes it inside a bound (Bounded), as window.pinFirst does. A request's watch registers it
// as it reads the connection (watchConnection), within the bound its caller gives the request
// (watchConnectionWithin); a forward does the same before subscribing to its reply inbox
// (startStoredForward); and a client follows the connection it installs (followStatus).
// connLives' lock is not held across that registration. A life followed from here knows no status
// of its connection's until a report is taken from its own listener or a read with the lock
// answers (observed).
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
// otherwise, taken once the drain has taken every report nats.go had sent (settled). It registers
// nothing and reads no state of nats.go's, so it never waits for nats.go's connection lock: a
// request takes it on its caller's goroutine before its send (watchedRequest).
func followedLife(conn *nats.Conn) <-chan struct{} {
	life := followed(conn)
	if life == nil {
		return nil
	}
	return life.settled()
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

// takeStates takes every report waiting on states into the record, in the order nats.go sent them,
// counting each (statusTaken). stateReading reads where nats.go may have dropped a report next to
// one taken (reportReading.take), and the status is then not sure until a read with the lock
// answers (observed) or a later report is taken with no such gap next to it, which nats.go sent
// after the one it dropped. The caller holds mu.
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

// statusMark is the count of reports taken from states (takeStates), which a read of the status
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
// read is taken by now, and is as new as the read or newer: the read then stands for nothing, and
// the record keeps what the reports say. With none, every report sent after the read is still to
// come, and a later take records it over this.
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
// reconnecting, disconnected or closed, except the reconnecting of a reconnect attempt whose
// handshake failed (connLife). It is taken once the drain has taken every report nats.go had sent
// (settled), so no drop nats.go has already reported ends it. A caller that takes it before it
// subscribes on conn holds a channel that a loss between the two closes too, as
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

// endedLife is the life CurrentLife returns for a closed connection: closed from the start.
var endedLife = func() <-chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}()

// lifeCurrent reports whether life, a channel current returned, is still open: nats.go has
// reported its connection neither reconnecting, disconnected nor closed since, a failed reconnect
// handshake's reconnecting aside (reportReading). It takes no lock nats.go holds.
func lifeCurrent(life <-chan struct{}) bool {
	select {
	case <-life:
		return false
	default:
		return true
	}
}

// drain takes each report on reports and ends the current life at each one that ends a life
// (reportReading.take), and acts on each count the watch read (endReconnected), one at a time,
// until the connection closes. A taker's ask to settle (settle) has it take every report already
// queued before it answers. A listener removed while the connection is open ends the
// reports and not the drain, which still acts on the watch's reads. The status record is taken from
// its own listener instead (takeStates), by whoever reads it.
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
			closed := false
		queued:
			for reports != nil {
				select {
				case status, open := <-reports:
					if !open {
						reports = nil
						break queued
					}
					if closed = l.takeReport(&reading, status, reports); closed {
						break queued
					}
				default:
					break queued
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
// to end, which would end
// what went out on the connection that came back. So each taker of a life for what it sends next
// takes it once settle has returned (settled); a taker that reads the reconnect count reads it
// before settle (watchConnection, watchUnowned, pinFirst), so no reconnect the count has seen
// leaves its drop's report to end the life taken after it. It waits for the drain's goroutine,
// which serves it between two reports and holds no lock of nats.go's, and costs a taker one
// hand-off to that goroutine.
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

// reportReading is what a reader of one listener knows of the reports it has taken from it, to
// tell the RECONNECTING of a reconnect attempt whose handshake failed from that of a drop. The
// drain keeps one for its own listener, and the status record one for its own (stateReading).
//
// nats.go reports CONNECTING as a reconnect attempt begins its handshake (processConnectInit,
// nats.go@v1.55.0 nats.go:2948), and CONNECTED once the handshake succeeded (:3310). When the
// handshake fails, it reports RECONNECTING at once (doReconnect, :3581-3588) and tries again. No
// request is written on such an attempt: the handshake holds nats.go's connection lock, and the
// bytes a publish made while the connection was down are written only after CONNECTED
// (flushReconnectPendingItems, :3603). So that RECONNECTING cuts no request off, and ends no life.
// A drain that takes it late, after the next attempt succeeded, would otherwise end the life that a
// request on the reconnected connection took, and that request would answer
// ErrRequestLostWithConnection although its connection is up.
//
// A RECONNECTING ends no life only when the report taken just before it was CONNECTING and nats.go
// can have dropped no report between the two: then they are next to each other in nats.go's order,
// and the RECONNECTING is that handshake's. nats.go drops a report when the listener's channel is
// full (notifyStatusListener, :6888-6899), and only the drain takes from it, so the channel was full
// at the next take after any drop. take reads that from what is left queued, and marks the place
// after the reports queued then as one a report may be missing from (gapAfter). The report missing
// there can be a drop's RECONNECTING, so the drain ends the current life as it passes a marked place:
// at the report taken just before it, whatever that report is. Nothing need come after the place:
// while the server stays down nats.go's dials fail and it reports nothing more (doReconnect,
// :3565-3575), so a rule that waited for the next report would keep the life of a drop that never
// reported. The orders a drop can make, each ended at the marked place:
//   - the CONNECTING dropped: the life ends at the marked place, and the RECONNECTING after it ends
//     the next one too, as every RECONNECTING did before;
//   - the CONNECTED of a handshake that succeeded dropped;
//   - a drop's own RECONNECTING dropped, alone or after a dropped CONNECTED: reading the next failed
//     handshake's RECONNECTING as one with nothing missing before it would keep a life the drop cut.
//
// Each of these needs the drain a whole channel behind nats.go, and each costs what the first does:
// a life ended that a request on the connection that came back may have taken. The exhaustive model
// of nats.go's reports (TestTheDrainEndsEveryDroppedLifeAndNoFailedHandshakesOne) checks the rule.
type reportReading struct {
	// taken counts the reports taken; each report is known by its count.
	taken uint64
	// connecting is the count of the last report taken when it was CONNECTING, and 0 otherwise.
	connecting uint64
	// gapAfter holds the counts of reports right after which nats.go may have dropped one.
	gapAfter []uint64
}

// take reads status, the next report taken, with queued reports left in a channel that holds
// capacity. It reports whether that report ends the current life, and whether nats.go may have
// dropped a report next to it, which the status record reads as a status it cannot trust
// (connLife.takeStates).
func (r *reportReading) take(status nats.Status, queued, capacity int) (ends, gap bool) {
	r.taken++
	n := r.taken
	gapBefore := slices.Contains(r.gapAfter, n-1)
	afterConnecting := r.connecting != 0 && r.connecting == n-1 && !gapBefore
	r.connecting = 0
	r.gapAfter = slices.DeleteFunc(r.gapAfter, func(after uint64) bool { return after < n })
	// The channel was full before this take when at least capacity-1 reports are left: a report
	// dropped since the last take came after those that were queued then, reports n+1 to
	// n+capacity-1. One nats.go sent since this take, which queued would count too, moves that
	// place one later at most, so both places are marked.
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
	// A report may be missing right before or right after this one.
	gap = gapBefore || slices.Contains(r.gapAfter, n)
	// One missing right after it ends the life as the drain passes that place.
	return ends || slices.Contains(r.gapAfter, n), gap
}

// endReconnected ends the current life when the first window pinned in it read a reconnect count
// below reconnects, the count the watch read: nats.go reconnected in that life. The drain calls it
// between two reports. A report still waiting in the listener can end the current life when the
// drain takes it, so the life is left to that report: ending it here as well would leave the report
// to end the next life, which a window may have pinned on the reconnected connection by then. A
// waiting report that ends no life (a CONNECTING, a CONNECTED, a failed handshake's RECONNECTING)
// leaves the life to the next check, one period later.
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
