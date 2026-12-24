package bus

import (
	"bytes"
	"io"
	"net"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestAFlapDuringTheEnsuresRequestRunsTheSecondDisconnectHookAtOnce(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	proxy := newFlapProxy(t, strings.TrimPrefix(uri, "nats://"))
	client, err := ConnectOwningStream([]string{"nats://" + proxy.addr()}, answered(t, WithName(t.Name()))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	disconnects := make(chan struct{}, 8)
	client.AddDisconnectHook(func() { disconnects <- struct{}{} })

	proxy.cutAndArm()
	testwait.Receive(t, "the first disconnect hook to run after the first outage", disconnects)
	proxy.admit()
	testwait.Receive(t, "a stream request of the reconnect's ensure to reach the proxy", proxy.dropped)
	testwait.Receive(t, "the second disconnect hook to run while the proxy refuses every reconnect", disconnects)
}

type flapProxy struct {
	t        *testing.T
	ln       net.Listener
	upstream string
	dropped  chan struct{}

	mu      sync.Mutex
	open    map[net.Conn]net.Conn
	refused bool
	armed   bool
}

func newFlapProxy(t *testing.T, upstream string) *flapProxy {
	t.Helper()
	ln, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("proxy listen: %v", err)
	}
	p := &flapProxy{t: t, ln: ln, upstream: upstream, dropped: make(chan struct{}, 1), open: map[net.Conn]net.Conn{}}
	t.Cleanup(func() {
		_ = ln.Close()
		p.mu.Lock()
		defer p.mu.Unlock()
		for c, u := range p.open {
			_ = c.Close()
			_ = u.Close()
		}
	})
	go p.accept()
	return p
}

func (p *flapProxy) addr() string { return p.ln.Addr().String() }

func (p *flapProxy) cutAndArm() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for c, u := range p.open {
		_ = c.Close()
		_ = u.Close()
		delete(p.open, c)
	}
	p.refused = true
	p.armed = true
}

func (p *flapProxy) admit() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refused = false
}

func (p *flapProxy) accept() {
	for {
		c, err := p.ln.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		refused := p.refused
		p.mu.Unlock()
		if refused {
			_ = c.Close()
			continue
		}
		u, err := net.Dial("tcp", p.upstream)
		if err != nil {
			_ = c.Close()
			continue
		}
		p.mu.Lock()
		p.open[c] = u
		p.mu.Unlock()
		go func() { _, _ = io.Copy(c, u); _ = c.Close() }()
		go p.forward(c, u)
	}
}

func (p *flapProxy) forward(c, u net.Conn) {
	defer func() {
		_ = c.Close()
		_ = u.Close()
		p.mu.Lock()
		delete(p.open, c)
		p.mu.Unlock()
	}()
	buf := make([]byte, 64*1024)
	for {
		n, err := c.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			p.mu.Lock()
			drop := p.armed && (bytes.Contains(chunk, []byte("PUB $JS.API.STREAM.")) || bytes.Contains(chunk, []byte("HPUB $JS.API.STREAM.")))
			if drop {
				p.armed = false
				p.refused = true
			}
			p.mu.Unlock()
			if drop {
				p.dropped <- struct{}{}
				return
			}
			if _, werr := u.Write(chunk); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}
