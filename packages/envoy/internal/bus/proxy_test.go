package bus_test

import (
	"bytes"
	"io"
	"net"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
)

type relayProxy struct {
	listener  net.Listener
	target    string
	relayed   string
	holding   atomic.Bool
	delay     atomic.Int64
	refuse    atomic.Bool
	held      chan struct{}
	reported  atomic.Int64
	opened    chan struct{}
	open      func()
	done      chan struct{}
	swallowed chan struct{}

	mu      sync.Mutex
	trigger []byte
	links   []*relayLink
}

type relayLink struct {
	client, server net.Conn
	swallow        atomic.Bool
}

func startRelayProxy(t *testing.T, uri string) *relayProxy {
	t.Helper()
	server, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("parse %q: %v", uri, err)
	}
	host := testport.LoopbackIP().String()
	listener, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatalf("proxy listen on %s: %v", host, err)
	}
	relayed := *server
	relayed.Host = listener.Addr().String()
	opened := make(chan struct{})
	p := &relayProxy{
		listener:  listener,
		target:    server.Host,
		relayed:   relayed.String(),
		held:      make(chan struct{}, 16),
		opened:    opened,
		open:      sync.OnceFunc(func() { close(opened) }),
		done:      make(chan struct{}),
		swallowed: make(chan struct{}, 1),
	}
	t.Cleanup(p.close)
	go p.serve()
	return p
}

func (p *relayProxy) url() string { return p.relayed }

func (p *relayProxy) hold() { p.holding.Store(true) }

func (p *relayProxy) newestClient() net.Conn {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.links[len(p.links)-1].client
}

func (p *relayProxy) serve() {
	for {
		client, err := p.listener.Accept()
		if err != nil {
			return
		}
		go p.relay(client)
	}
}

func (p *relayProxy) relay(client net.Conn) {
	link := &relayLink{client: client}
	p.mu.Lock()
	p.links = append(p.links, link)
	p.mu.Unlock()
	if p.holding.Load() {
		p.report()
		select {
		case <-p.opened:
		case <-p.done:
			_ = client.Close()
			return
		}
	}
	if delay := time.Duration(p.delay.Load()); delay > 0 {
		p.report()
		select {
		case <-time.After(delay):
		case <-p.done:
			_ = client.Close()
			return
		}
	}
	if p.refuse.Load() {
		_ = client.Close()
		return
	}
	server, err := net.Dial("tcp", p.target)
	if err != nil {
		_ = client.Close()
		return
	}
	p.mu.Lock()
	link.server = server
	p.mu.Unlock()
	go func() {
		_, _ = io.Copy(client, server)
		_ = client.Close()
	}()
	p.forward(link)
}

func (p *relayProxy) report() {
	p.reported.Add(1)
	select {
	case p.held <- struct{}{}:
	default:
	}
}

func (p *relayProxy) forward(link *relayLink) {
	defer func() { _ = link.server.Close() }()
	buf := make([]byte, 32*1024)
	var held []byte
	for {
		n, err := link.client.Read(buf)
		if n > 0 {
			if link.swallow.Load() {
				held = append(held, buf[:n]...)
				if p.carriesTrigger(held) {
					select {
					case p.swallowed <- struct{}{}:
					default:
					}
				}
			} else if _, err := link.server.Write(buf[:n]); err != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (p *relayProxy) carriesTrigger(held []byte) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.trigger) > 0 && bytes.Contains(held, p.trigger)
}

func (p *relayProxy) arm(trigger string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.trigger = []byte(trigger)
	for _, link := range p.links {
		link.swallow.Store(true)
	}
}

func (p *relayProxy) drop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, link := range p.links {
		_ = link.client.Close()
		if link.server != nil {
			_ = link.server.Close()
		}
	}
	p.links = nil
}

func (p *relayProxy) close() {
	_ = p.listener.Close()
	close(p.done)
	p.drop()
}

const relayGreeting = "INFO {}\r\n"

func greetingServer(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", net.JoinHostPort(testport.LoopbackIP().String(), "0"))
	if err != nil {
		t.Fatalf("greeting server listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_, _ = io.WriteString(conn, relayGreeting)
			_ = conn.Close()
		}
	}()
	return listener.Addr().String()
}
