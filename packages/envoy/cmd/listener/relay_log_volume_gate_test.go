package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// volumeGate holds one durable-create request on the link that sent it. Only that link's
// client-to-server pump waits. Its reverse pump and all other links keep forwarding, so the
// listener can report its binding loss and its session-consumer connection can finish both
// hand-overs before the rebuild creates the durable. Release forwards the original bytes, then
// later operations, on the same socket; no request is replayed on another connection.
type volumeGate struct {
	listener net.Listener
	url      string
	target   string
	ctx      context.Context
	mu       sync.Mutex
	links    map[net.Conn]net.Conn
	closed   bool
	armed    bool
	durable  string
	reached  chan string
	released chan struct{}
	once     sync.Once
}

func startVolumeGate(t *testing.T, uri, durable string) *volumeGate {
	t.Helper()
	server, err := url.Parse(uri)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	relayed := *server
	relayed.Host = listener.Addr().String()
	g := &volumeGate{listener: listener, url: relayed.String(), target: server.Host,
		ctx: testwait.Context(t), links: map[net.Conn]net.Conn{}, durable: durable,
		reached: make(chan string, 1), released: make(chan struct{})}
	t.Cleanup(g.close)
	go g.serve()
	return g
}

func (g *volumeGate) serve() {
	for {
		client, err := g.listener.Accept()
		if err != nil {
			return
		}
		go g.forward(client)
	}
}

func (g *volumeGate) forward(client net.Conn) {
	defer client.Close()
	server, err := (&net.Dialer{}).DialContext(g.ctx, "tcp", g.target)
	if err != nil {
		return
	}
	defer server.Close()
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return
	}
	g.links[client] = server
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		delete(g.links, client)
		g.mu.Unlock()
	}()
	go func() {
		_, _ = io.Copy(client, server)
		_ = client.Close()
	}()
	reader := bufio.NewReader(client)
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return
		}
		operation := line
		fields := strings.Fields(string(line))
		if len(fields) >= 3 && (fields[0] == "PUB" || fields[0] == "HPUB") {
			size, err := strconv.Atoi(fields[len(fields)-1])
			if err != nil || size < 0 {
				return
			}
			operation = make([]byte, len(line)+size+2)
			copy(operation, line)
			if _, err := io.ReadFull(reader, operation[len(line):]); err != nil {
				return
			}
			if g.selectCreate(fields[1]) {
				g.reached <- fmt.Sprintf("%s on link %s", fields[1], client.RemoteAddr())
				select {
				case <-g.released:
				case <-g.ctx.Done():
					return
				}
			}
		}
		if _, err := server.Write(operation); err != nil {
			return
		}
	}
}

// selectCreate selects the first create after arm, across all links. The mutex protects only
// selection; the selected link's pump waits after releasing it.
func (g *volumeGate) selectCreate(subject string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	create := "$JS.API.CONSUMER.CREATE." + bus.Stream + "." + g.durable
	legacy := "$JS.API.CONSUMER.DURABLE.CREATE." + bus.Stream + "." + g.durable
	if !g.armed || !(subject == create || strings.HasPrefix(subject, create+".") || subject == legacy) {
		return false
	}
	g.armed = false
	return true
}

func (g *volumeGate) arm() {
	g.mu.Lock()
	g.armed = true
	g.mu.Unlock()
}

func (g *volumeGate) release() { g.once.Do(func() { close(g.released) }) }

func (g *volumeGate) close() {
	g.release()
	_ = g.listener.Close()
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closed = true
	for client, server := range g.links {
		_ = client.Close()
		_ = server.Close()
	}
}
