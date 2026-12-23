package bus_test

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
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

// A relay that holds more connections than held's buffer keeps lets every one of them through once
// it is opened. Nothing reads held here, as in a row that holds a reconnect and never counts it, so a
// report that waited for room in held would keep each connection past the buffer from the server
// for good. The server greets each connection it accepts, so the row needs no NATS.
func TestARelayOpenedWithMoreHeldConnectionsThanItsReportBufferLetsEachThrough(t *testing.T) {
	t.Parallel()
	const connections = 20
	proxy := startRelayProxy(t, "nats://"+greetingServer(t))
	if connections <= cap(proxy.held) {
		t.Fatalf("the row holds %d connections, no more than held's buffer of %d, so no report could wait for room", connections, cap(proxy.held))
	}
	proxy.hold()
	greeted := make(chan error, connections)
	for range connections {
		conn, err := net.Dial("tcp", proxy.listener.Addr().String())
		if err != nil {
			t.Fatalf("dial the relay: %v", err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		go func() {
			line, err := bufio.NewReader(conn).ReadString('\n')
			if err == nil && line != relayGreeting {
				err = fmt.Errorf("read %q, want the server's greeting %q", line, relayGreeting)
			}
			greeted <- err
		}()
	}
	testwait.Until(t, fmt.Sprintf("the relay to report all %d connections held", connections), func() (int64, bool) {
		n := proxy.reported.Load()
		return n, n == connections
	})
	select {
	case err := <-greeted:
		t.Fatalf("a connection reached the server while the relay held it (%v)", err)
	default:
	}
	proxy.open()
	for i := range connections {
		if err := testwait.Receive(t, fmt.Sprintf("held connection %d of %d to reach the server once the relay opened", i+1, connections), greeted); err != nil {
			t.Fatalf("held connection %d of %d: %v", i+1, connections, err)
		}
	}
}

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
