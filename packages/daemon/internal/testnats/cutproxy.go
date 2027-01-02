package testnats

import (
	"io"
	"net"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testport"
)

type CutProxy struct {
	Addr    string
	mu      sync.Mutex
	conns   []net.Conn
	refused bool
}

func NewCutProxy(t testing.TB, upstream string) *CutProxy {
	t.Helper()
	return newCutProxy(t, upstream, func(client, server net.Conn) {
		go func() { _, _ = io.Copy(server, client); server.Close() }()
		go func() { _, _ = io.Copy(client, server); client.Close() }()
	})
}

func newCutProxy(t testing.TB, upstream string, relay func(client, server net.Conn)) *CutProxy {
	t.Helper()
	ln, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	p := &CutProxy{Addr: ln.Addr().String()}
	go func() {
		for {
			client, err := ln.Accept()
			if err != nil {
				return
			}
			p.mu.Lock()
			refused := p.refused
			p.mu.Unlock()
			if refused {
				client.Close()
				continue
			}
			server, err := net.Dial("tcp", upstream)
			if err != nil {
				client.Close()
				continue
			}
			p.mu.Lock()
			p.conns = append(p.conns, client, server)
			p.mu.Unlock()
			relay(client, server)
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		p.Drop()
	})
	return p
}

func (p *CutProxy) Drop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		c.Close()
	}
	p.conns = nil
}

func (p *CutProxy) Cut() {
	p.mu.Lock()
	p.refused = true
	p.mu.Unlock()
	p.Drop()
}

func (p *CutProxy) Restore() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refused = false
}
