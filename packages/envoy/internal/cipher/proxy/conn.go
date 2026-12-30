package proxy

import (
	"bytes"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
)

// chanListener is how a connection the outer server hijacked reaches the inner one: a listener
// with no socket of its own, whose Accept answers whatever serveConnect hands it. The inner
// http.Server is an ordinary server on it, so every request on a bound host is parsed, bounded
// and answered by net/http rather than by anything written here.
type chanListener struct {
	ch     chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newChanListener() *chanListener {
	return &chanListener{ch: make(chan net.Conn), closed: make(chan struct{})}
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

// Close ends the inner server's Accept loop. It is idempotent: the drain closes it, and a
// hand-over racing that close reads the same channel and closes its own connection instead.
func (l *chanListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

// Addr is what the inner server logs and nothing else reads: these connections are hijacked
// from the outer listener and this one owns no address.
func (l *chanListener) Addr() net.Addr { return &net.TCPAddr{} }

// hand gives c to the inner server, and answers false when the drain has closed the listener,
// in which case the caller owns c and closes it.
func (l *chanListener) hand(c net.Conn) bool {
	select {
	case l.ch <- c:
		return true
	case <-l.closed:
		return false
	}
}

// prefixConn reads rest before the connection under it. A client that wrote its first bytes -
// a TLS ClientHello, or a tunnel's first record - without waiting for the proxy's "200
// Connection established" leaves them in the bufio.Reader net/http hands back with the hijacked
// connection, where neither tls.Server nor a copy loop would ever see them.
type prefixConn struct {
	net.Conn
	rest *bytes.Reader
}

func (c *prefixConn) Read(b []byte) (int, error) {
	if c.rest.Len() > 0 {
		return c.rest.Read(b)
	}
	return c.Conn.Read(b)
}

// idleConn closes the connection under it once no byte has crossed it in either direction for
// idle. It wraps the client's own connection, through which every byte of a tunnel and every
// byte of a decrypted connection passes in both directions, so one wrapper bounds both: a read
// is a byte from the command and a write is a byte on its way back to it.
//
// A read takes the last byte's time as it returns, the first moment its bytes are known. A write
// takes it as it starts, before it hands its bytes on: they can reach the command, and the command
// can act on them, before the write returns, so a time taken at that return can come after a
// moment the command has already reached. An upgrade's 101 is such a write: a time taken at its
// return would start a quiet joined connection's window after the command had already read the
// 101. A write that never returns, to a command that reads nothing, is still bounded by the time
// it started at.
//
// The last byte's time is an atomic store per read and per write, taken from the server's clock
// (Options.Clock) - on the real clock no syscall and no lock, and no deadline reset - read by one
// timer on that clock that re-arms itself for what is left of the window. So a connection moving
// bytes costs two atomic stores per buffer and at most two timer wakeups per idle window.
type idleConn struct {
	net.Conn
	idle  time.Duration
	clock clock.Clock
	last  atomic.Int64 // the last byte's time, UnixNano

	// The timer and the closed flag are the one piece of shared state the timer's own
	// goroutine and the connection's touch. The lock is held over the timer's first arming
	// too, so the goroutine that fires it cannot read the field before it is written.
	mu     sync.Mutex
	timer  clock.Timer
	closed bool
}

func newIdleConn(c net.Conn, idle time.Duration, cl clock.Clock) net.Conn {
	if idle <= 0 {
		return c
	}
	ic := &idleConn{Conn: c, idle: idle, clock: cl}
	ic.last.Store(cl.Now().UnixNano())
	ic.mu.Lock()
	ic.timer = cl.AfterFunc(idle, ic.check)
	ic.mu.Unlock()
	return ic
}

// check ends the connection when the window has run out, and otherwise waits out what is left of
// it. Reading the clock rather than resetting the timer on every byte is what keeps the cost of
// a busy connection to an atomic store.
func (c *idleConn) check() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	if since := c.clock.Now().Sub(time.Unix(0, c.last.Load())); since < c.idle {
		c.timer.Reset(c.idle - since)
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()
	c.Close()
}

func (c *idleConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if n > 0 {
		c.last.Store(c.clock.Now().UnixNano())
	}
	return n, err
}

func (c *idleConn) Write(b []byte) (int, error) {
	if len(b) > 0 {
		c.last.Store(c.clock.Now().UnixNano())
	}
	return c.Conn.Write(b)
}

func (c *idleConn) Close() error {
	c.mu.Lock()
	c.closed = true
	c.timer.Stop()
	c.mu.Unlock()
	return c.Conn.Close()
}

// cutConn carries no byte it reads once the cut is decided. A read deadline in the past is a
// request and not a stop: it wakes a read parked in the poller, but a read whose socket became
// readable before that goroutine ran finds the poller already ready, and poll_runtime_pollWait
// answers pollNoError without reading the deadline again (runtime/netpoll.go), so the syscall
// runs and hands back the bytes. That is how the one read in flight when the grant stops
// carrying a joined connection can still return a frame the command wrote after it was told
// the stream had ended, and carry it to the service. This wrapper decides that in the proxy
// instead of in the kernel, where the decision is a flag the read is checked against rather
// than a deadline the read may never look at again.
//
// It sits under the decrypted connection's TLS rather than over it because net/http fills
// r.TLS only for a *tls.Conn it accepted, and every decision on a bound host reads
// r.TLS.ServerName (sniOf): a wrapper over the TLS would leave every one of those decisions
// with nothing to read.
type cutConn struct {
	net.Conn
	stopped atomic.Bool

	// calls is how many calls run on the connection that no cut has ended, and cut is whether one
	// has ended a call of it (enterCall).
	mu    sync.Mutex
	calls int
	cut   bool
}

// enterCall counts one call in on c, and answers what counts it out, once: as cut when the watch
// ends the call, and otherwise as the call returns. An HTTP/2 connection carries calls of several
// grants, so a cut closes it only once no call is left on it, watchCloseBound after the last one
// went, whatever still waits to be written to the command.
func (s *Server) enterCall(c *cutConn) (leave func(cut bool)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	left := false
	return func(cut bool) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if left {
			return
		}
		left = true
		c.calls--
		c.cut = c.cut || cut
		if c.cut && c.calls == 0 {
			s.clock.AfterFunc(watchCloseBound, c.closeUnused)
		}
	}
}

func (c *cutConn) closeUnused() {
	c.mu.Lock()
	unused := c.calls == 0
	c.mu.Unlock()
	if unused {
		c.Conn.Close()
	}
}

// errCut ends the copy of a cut connection. Nothing answers it: the join's copy returns with
// it, the upgrade's ServeHTTP returns with it, and the call logs its own line as it always
// does, since the cut has already logged why the join ended where it was decided.
var errCut = errors.New("airlock: the grant no longer carries this connection")

func (c *cutConn) Read(b []byte) (int, error) {
	if c.stopped.Load() {
		return 0, errCut
	}
	n, err := c.Conn.Read(b)
	if c.stopped.Load() {
		return 0, errCut
	}
	return n, err
}

// bothEnds closes a tunnel's two connections as one, so the registry holds one entry per tunnel
// and the drain closes the command's side and the service's side together.
type bothEnds struct{ client, upstream io.Closer }

func (b bothEnds) Close() error {
	err := b.client.Close()
	if upstreamErr := b.upstream.Close(); err == nil {
		err = upstreamErr
	}
	return err
}

// tunnelCut closes a tunnel's ends for the watch, whose cut can come before they are open.
type tunnelCut struct {
	mu    sync.Mutex
	cut   bool
	close func()
}

func (t *tunnelCut) open(end func()) {
	t.mu.Lock()
	t.close = end
	cut := t.cut
	t.mu.Unlock()
	if cut {
		end()
	}
}

func (t *tunnelCut) end() {
	t.mu.Lock()
	t.cut = true
	end := t.close
	t.mu.Unlock()
	if end != nil {
		end()
	}
}

// track registers c as a connection the drain must close. http.Server.Shutdown neither closes a
// hijacked connection nor waits for one, and every tunnel and every bound connection of this
// proxy is hijacked out of the outer server, so without this registry a drain would return with
// the command's connections still open and the pod still holding its grant's values.
func (s *Server) track(c io.Closer) {
	s.openMu.Lock()
	defer s.openMu.Unlock()
	s.open[c] = struct{}{}
}

// forget drops a connection that has closed on its own.
func (s *Server) forget(c io.Closer) {
	s.openMu.Lock()
	defer s.openMu.Unlock()
	delete(s.open, c)
}

// closeOpen closes every connection the registry holds and empties it.
func (s *Server) closeOpen() {
	s.openMu.Lock()
	open := make([]io.Closer, 0, len(s.open))
	for c := range s.open {
		open = append(open, c)
	}
	clear(s.open)
	s.openMu.Unlock()
	for _, c := range open {
		c.Close()
	}
}
