package testdb

import (
	"bufio"
	"io"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/testport"
)

// Counted is dsn reached through a TCP proxy on a loopback address of its own (testport.LoopbackIP)
// that passes bytes both ways as they come and counts the bytes the server sends: what the clients
// that connect through it read from Postgres, protocol framing included. The proxy and every
// connection through it close when the test ends, before the database is dropped.
func Counted(t testing.TB, dsn string) (string, *atomic.Int64) {
	t.Helper()
	listener, upstream, through := listenProxy(t, dsn, "the counting Postgres proxy", false)
	p := startProxy(t, listener, upstream)
	sent := new(atomic.Int64)
	p.serve(func(client net.Conn) {
		p.forward(client, func(client, server net.Conn) {
			_, _ = io.Copy(countingWriter{client, sent}, server)
		})
	})
	return through, sent
}

type countingWriter struct {
	w io.Writer
	n *atomic.Int64
}

func (c countingWriter) Write(b []byte) (int, error) {
	n, err := c.w.Write(b)
	c.n.Add(int64(n))
	return n, err
}

// RoundTrips is dsn reached through a proxy as Counted's is, which counts the times a client asks
// the server for an answer and waits for it: each Sync and each simple query. A statement that a
// client prepares first is a round trip of its own, and so is a pool's ping.
func RoundTrips(t testing.TB, dsn string) (string, *atomic.Int64) {
	t.Helper()
	listener, upstream, through := listenProxy(t, dsn, "the round trip Postgres proxy", false)
	p := startProxy(t, listener, upstream)
	trips := new(atomic.Int64)
	p.serve(func(client net.Conn) {
		p.forwardBoth(client, func(client, server net.Conn) {
			in := bufio.NewReader(client)
			for untyped := true; ; {
				message, err := nextMessage(in, untyped)
				if err != nil {
					return
				}
				if untyped {
					untyped = negotiates(message)
				} else if message[0] == 'S' || message[0] == 'Q' {
					trips.Add(1)
				}
				if _, err := server.Write(message); err != nil {
					return
				}
			}
		}, func(client, server net.Conn) {
			_, _ = io.Copy(client, server)
		})
	})
	return through, trips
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
