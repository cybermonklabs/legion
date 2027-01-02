package testdb

import (
	"bytes"
	"io"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/testport"
)

// Delayed returns a URL for a test-owned TCP proxy that delays client-to-server
// traffic. The delay starts when the proxy reads each chunk, so a client that
// waits between statements pays for each round trip, not for each TCP chunk.
// Test cleanup closes the proxy and its connections before dropping the database.
func Delayed(t testing.TB, dsn string, delay time.Duration) string {
	t.Helper()
	listener, upstream, through := listenProxy(t, dsn, "the delayed Postgres proxy", false)
	p := startProxy(t, listener, upstream)
	p.serve(func(client net.Conn) {
		p.forwardBoth(client, func(client, server net.Conn) {
			p.relayDelayed(client, server, delay)
		}, func(client, server net.Conn) {
			_, _ = io.Copy(client, server)
		})
	})
	return through
}

// Counted is dsn reached through a TCP proxy on a loopback address of its own (testport.LoopbackIP)
// that passes bytes both ways as they come and counts the bytes the server sends: what the clients
// that connect through it read from Postgres, protocol framing included. The proxy and every
// connection through it close when the test ends, as Delayed's do; the URL it answers is
// listenProxy's, as Delayed's is.
func Counted(t testing.TB, dsn string) (string, *atomic.Int64) {
	t.Helper()
	listener, upstream, through := listenProxy(t, dsn, "the counting Postgres proxy", false)
	p := startProxy(t, listener, upstream)
	sent := new(atomic.Int64)
	tap := WireTap
	var conns atomic.Int64
	p.serve(func(client net.Conn) {
		conn := int(conns.Add(1))
		p.forwardBoth(client, func(client, server net.Conn) {
			_, _ = io.Copy(tapWriter{w: server, n: sent, conn: conn, tap: tap}, client)
		}, func(client, server net.Conn) {
			_, _ = io.Copy(countingWriter{w: client, n: sent, conn: conn, tap: tap}, server)
		})
	})
	return through, sent
}

// WireTap, when set before Counted is called, is given each chunk that proxy passes: the
// connection's number in accept order, whether the chunk goes to the client, the count of server
// bytes before it, and its bytes. It is a probe's, never merged.
var WireTap func(conn int, toClient bool, at int64, b []byte)

type countingWriter struct {
	w    io.Writer
	n    *atomic.Int64
	conn int
	tap  func(conn int, toClient bool, at int64, b []byte)
}

// Write counts b before the client can read it, so the count is never behind what a client has read.
func (c countingWriter) Write(b []byte) (int, error) {
	at := c.n.Add(int64(len(b))) - int64(len(b))
	if c.tap != nil {
		c.tap(c.conn, true, at, b)
	}
	return c.w.Write(b)
}

type tapWriter struct {
	w    io.Writer
	n    *atomic.Int64
	conn int
	tap  func(conn int, toClient bool, at int64, b []byte)
}

func (c tapWriter) Write(b []byte) (int, error) {
	if c.tap != nil {
		c.tap(c.conn, false, c.n.Load(), b)
	}
	return c.w.Write(b)
}

func listenProxy(t testing.TB, dsn, proxy string, plain bool) (net.Listener, string, string) {
	t.Helper()
	const named = "the database URL to proxy"
	target, err := pgconn.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("pgx refuses %s", named)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for %s: %v", proxy, err)
	}
	address := listener.Addr().(*net.TCPAddr)
	through, err := rewriteDSN(named, dsn, rewrite{host: address.IP.String(), port: uint16(address.Port), plain: plain})
	if err != nil {
		_ = listener.Close()
		t.Fatal(err)
	}
	return listener, net.JoinHostPort(target.Host, strconv.Itoa(int(target.Port))), through
}

type proxy struct {
	listener net.Listener
	upstream string

	mu     sync.Mutex
	closed bool
	conns  map[net.Conn]struct{}
	wg     sync.WaitGroup
}

func startProxy(t testing.TB, listener net.Listener, upstream string) *proxy {
	p := &proxy{listener: listener, upstream: upstream, conns: map[net.Conn]struct{}{}}
	t.Cleanup(p.close)
	return p
}

func (p *proxy) serve(accept func(client net.Conn)) {
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		for {
			client, err := p.listener.Accept()
			if err != nil {
				return
			}
			accept(client)
		}
	}()
}

func (p *proxy) forward(client net.Conn, toClient func(client, server net.Conn)) {
	p.forwardBoth(client, func(client, server net.Conn) {
		_, _ = io.Copy(server, client)
	}, toClient)
}

func (p *proxy) forwardBoth(client net.Conn, toServer, toClient func(client, server net.Conn)) {
	server, err := net.Dial("tcp", p.upstream)
	if err != nil {
		_ = client.Close()
		return
	}
	if !p.track(client, server) {
		return
	}
	p.wg.Add(2)
	go func() {
		defer p.wg.Done()
		toServer(client, server)
		p.untrack(client, server)
	}()
	go func() {
		defer p.wg.Done()
		toClient(client, server)
		p.untrack(client, server)
	}()
}

func (p *proxy) track(conns ...net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		for _, conn := range conns {
			_ = conn.Close()
		}
		return false
	}
	for _, conn := range conns {
		p.conns[conn] = struct{}{}
	}
	return true
}

func (p *proxy) untrack(conns ...net.Conn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, conn := range conns {
		delete(p.conns, conn)
		_ = conn.Close()
	}
}

func (p *proxy) close() {
	p.mu.Lock()
	p.closed = true
	_ = p.listener.Close()
	for conn := range p.conns {
		_ = conn.Close()
	}
	clear(p.conns)
	p.mu.Unlock()
	p.wg.Wait()
}

type chunk struct {
	data []byte
	due  time.Time
}

// Read ahead so each chunk's delay starts when the proxy reads it, not when the previous delay ends.
func (p *proxy) relayDelayed(client, server net.Conn, delay time.Duration) {
	chunks := make(chan chunk, 64)
	go func() {
		defer close(chunks)
		buffer := make([]byte, 64<<10)
		for {
			n, err := client.Read(buffer)
			if n > 0 {
				chunks <- chunk{data: bytes.Clone(buffer[:n]), due: time.Now().Add(delay)}
			}
			if err != nil {
				return
			}
		}
	}()
	for next := range chunks {
		time.Sleep(time.Until(next.due))
		if _, err := server.Write(next.data); err != nil {
			// Close the connection and drain the channel so the reader can exit.
			p.untrack(client, server)
			for range chunks {
			}
			return
		}
	}
}
