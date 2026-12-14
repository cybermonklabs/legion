//go:build e2e

package daemon

import (
	encodingbinary "encoding/binary"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// statesListenBarrier holds the shared listener hub's LISTEN request on the restarted
// Dispatch's database connection. The hub signals every wake on connection, even without
// a PostgreSQL notification; holding its LISTEN prevents that synthetic wake as well.
// Other connections and statements are forwarded without modification.
type statesListenBarrier struct {
	listener net.Listener
	upstream string
	reached  chan struct{}
	release  chan struct{}
	once     sync.Once
	seen     sync.Once
}

func newStatesListenBarrier(t *testing.T, database string) (*statesListenBarrier, string) {
	t.Helper()
	u, err := url.Parse(database)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() == "" {
		t.Fatalf("parse Dispatch database URL for LISTEN barrier: %v", err)
	}
	if u.Query().Get("sslmode") != "disable" {
		t.Fatal("LISTEN barrier requires the scratch database URL to set sslmode=disable")
	}
	port := u.Port()
	if port == "" {
		port = "5432"
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for Dispatch database connections: %v", err)
	}
	b := &statesListenBarrier{listener: listener, upstream: net.JoinHostPort(u.Hostname(), port), reached: make(chan struct{}), release: make(chan struct{})}
	go b.serve()
	t.Cleanup(func() { b.unblock(); _ = listener.Close() })
	u.Host = listener.Addr().String()
	return b, u.String()
}

func (b *statesListenBarrier) unblock() { b.once.Do(func() { close(b.release) }) }

func (b *statesListenBarrier) serve() {
	for {
		client, err := b.listener.Accept()
		if err != nil {
			return
		}
		go b.forward(client)
	}
}

func (b *statesListenBarrier) forward(client net.Conn) {
	defer client.Close()
	server, err := net.Dial("tcp", b.upstream)
	if err != nil {
		return
	}
	defer server.Close()
	go func() { _, _ = io.Copy(client, server); _ = client.Close() }()

	// The first frontend packet has a length but no type. The scratch URL disables TLS,
	// so all subsequent packets are ordinary PostgreSQL frontend frames.
	var size [4]byte
	if _, err := io.ReadFull(client, size[:]); err != nil {
		return
	}
	n := encodingbinary.BigEndian.Uint32(size[:])
	if n < 4 || n > 1<<24 {
		return
	}
	startup := make([]byte, int(n))
	copy(startup, size[:])
	if _, err := io.ReadFull(client, startup[4:]); err != nil {
		return
	}
	if _, err := server.Write(startup); err != nil {
		return
	}
	for {
		var header [5]byte
		if _, err := io.ReadFull(client, header[:]); err != nil {
			return
		}
		n := encodingbinary.BigEndian.Uint32(header[1:])
		if n < 4 || n > 1<<26 {
			return
		}
		body := make([]byte, int(n)-4)
		if _, err := io.ReadFull(client, body); err != nil {
			return
		}
		if header[0] == 'Q' && strings.Contains(strings.ToLower(string(body)), "listen dispatch_check_states_owed") {
			b.seen.Do(func() { close(b.reached) })
			<-b.release
		}
		if _, err := server.Write(header[:]); err != nil {
			return
		}
		if _, err := server.Write(body); err != nil {
			return
		}
	}
}

func (b *statesListenBarrier) String() string {
	return fmt.Sprintf("LISTEN barrier on %s", b.listener.Addr())
}
