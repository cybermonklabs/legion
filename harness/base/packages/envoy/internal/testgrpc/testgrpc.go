// Package testgrpc serves a test's gRPC stand-in and stops it without waiting on a peer that the
// test does not own.
package testgrpc

import (
	"net"
	"sync"
	"testing"

	"google.golang.org/grpc"
)

// Serve serves server on a port of 127.0.0.1 until t ends, and answers its address. When t ends it
// closes every connection the server accepted before it stops the server: grpc's Server.Stop waits
// up to 120 s for a connection still in its HTTP/2 handshake, and any process of the machine can
// connect to the port and send nothing.
func Serve(t testing.TB, server *grpc.Server) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("testgrpc: listen on loopback: %v", err)
	}
	owned := &ownedListener{Listener: listener}
	go func() { _ = server.Serve(owned) }()
	t.Cleanup(func() {
		owned.closeAll()
		server.Stop()
	})
	return listener.Addr().String()
}

type ownedListener struct {
	net.Listener
	mu     sync.Mutex
	closed bool
	conns  []net.Conn
}

func (l *ownedListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		_ = conn.Close()
		return nil, net.ErrClosed
	}
	l.conns = append(l.conns, conn)
	return conn, nil
}

func (l *ownedListener) closeAll() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	_ = l.Listener.Close()
	for _, conn := range l.conns {
		_ = conn.Close()
	}
}
