package testdb

import (
	"io"
	"net"
	"strconv"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// listenProxy is a listener on 127.0.0.1 for a proxy to the server pgconn.ParseConfig reads from
// dsn, that server's address, which the proxy dials, and dsn rewritten by rewriteDSN to reach the
// listener, with TLS off where plain is set. proxy names the proxy in the refusal of a listen that
// fails. Outage and CommitFaults take their URLs from it.
func listenProxy(t testing.TB, dsn, proxy string, plain bool) (net.Listener, string, string) {
	t.Helper()
	const named = "the database URL to proxy"
	target, err := pgconn.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("pgx refuses %s", named)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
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

// proxy is a TCP proxy on 127.0.0.1 to a Postgres: its listener, the server it dials, the
// connections open through it and the goroutines that serve them. It closes, with every
// connection through it, when the test ends, and a connection it takes after that is closed at
// once.
type proxy struct {
	listener net.Listener
	upstream string

	mu     sync.Mutex
	closed bool
	conns  map[net.Conn]struct{}
	wg     sync.WaitGroup
}

// startProxy is a proxy on listener to upstream, closed at the test's end.
func startProxy(t testing.TB, listener net.Listener, upstream string) *proxy {
	p := &proxy{listener: listener, upstream: upstream, conns: map[net.Conn]struct{}{}}
	t.Cleanup(p.close)
	return p
}

// serve hands each connection the proxy accepts to accept, on a goroutine of its own that the
// proxy's close waits for, until the listener closes.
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

// forward dials the server for client and relays the pair both ways: client to server through
// toServer, server to client through toClient, each on a goroutine of its own. The pair closes
// once either way ends.
func (p *proxy) forward(client net.Conn, toServer, toClient func(client, server net.Conn)) {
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

// copyToServer copies the client's bytes to the server as they come.
func copyToServer(client, server net.Conn) {
	_, _ = io.Copy(server, client)
}

// track records conns, and closes them instead when the proxy is already closed.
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

// untrack closes conns, a pair once either way ends.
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
