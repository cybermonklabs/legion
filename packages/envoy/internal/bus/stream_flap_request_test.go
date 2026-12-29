package bus

import (
	"bytes"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestAFlapDuringTheEnsuresRequestRunsTheSecondDisconnectHookAtOnce(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	proxy := newFlapProxy(t, strings.TrimPrefix(uri, "nats://"))
	client, err := ConnectOwningStream([]string{"nats://" + proxy.addr()}, WithName(t.Name()))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	disconnects := make(chan time.Time, 8)
	client.AddDisconnectHook(func() { disconnects <- time.Now() })

	proxy.cutAndArm(time.Second)
	testwait.Receive(t, "the first disconnect hook to run after the first outage", disconnects)
	dropped := testwait.Receive(t, "a stream request of the reconnect's ensure to reach the proxy", proxy.dropped)
	if late := testwait.Receive(t, "the second disconnect hook to run", disconnects).Sub(dropped); late > 2*time.Second {
		t.Fatalf("the second disconnect hook ran %s after the second outage began, want at once: the ensure hook held nats.go's callback goroutine on its unanswered stream request", late)
	}
}

type flapProxy struct {
	t        *testing.T
	ln       net.Listener
	upstream string
	dropped  chan time.Time

	mu          sync.Mutex
	open        map[net.Conn]net.Conn
	refuseUntil time.Time
	armed       bool
}

func newFlapProxy(t *testing.T, upstream string) *flapProxy {
	t.Helper()
	ln, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("proxy listen: %v", err)
	}
	p := &flapProxy{t: t, ln: ln, upstream: upstream, dropped: make(chan time.Time, 1), open: map[net.Conn]net.Conn{}}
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

func (p *flapProxy) cutAndArm(refuse time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for c, u := range p.open {
		_ = c.Close()
		_ = u.Close()
		delete(p.open, c)
	}
	p.refuseUntil = time.Now().Add(refuse)
	p.armed = true
}

func (p *flapProxy) accept() {
	for {
		c, err := p.ln.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		refused := time.Now().Before(p.refuseUntil)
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
				p.refuseUntil = time.Now().Add(3 * time.Second)
			}
			p.mu.Unlock()
			if drop {
				p.dropped <- time.Now()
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
