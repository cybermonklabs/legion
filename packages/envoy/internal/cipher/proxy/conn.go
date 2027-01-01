package proxy

import (
	"bytes"
	"errors"
	"io"
	"net"
	"sync/atomic"
)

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
	// requests is how many requests are being answered on the connection, and ended, under
	// carriedCalls.mu, how many of them the watch has cut and have not returned yet. over is
	// whether nothing may follow the calls that a cut found here (cutLocked).
	requests atomic.Int32
	ended    int32
	over     bool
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
