// Package faultproxy has two proxies for a test that ends a process at an exact step: one for lines of
// JSON over TCP, and one for HTTP. Each can hold a request or its answer until the test lets it go or
// drops it. A dropped message is lost with its connection, as when the network or the other side ends.
package faultproxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"path"
	"slices"
	"sync"
	"time"
)

// Gate holds messages by name. A line of JSON has its type as its name. An HTTP request has its method
// and the last part of its path, as in "PUT reports", and its answer has " answer" after that. The zero
// Gate holds nothing.
type Gate struct {
	mu    sync.Mutex
	holds []*Held
}

// Held is a hold for one message.
type Held struct {
	name    string
	reached chan struct{}
	decided chan bool
	once    sync.Once
	gone    chan struct{}
}

// Hold holds the next message with this name, and only that one. Holds of the same name take the
// messages in the order of the holds.
func (g *Gate) Hold(name string) *Held {
	h := &Held{name: name, reached: make(chan struct{}), decided: make(chan bool, 1), gone: make(chan struct{})}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.holds = append(g.holds, h)
	return h
}

// Reached is closed when the message is there and waits.
func (h *Held) Reached() <-chan struct{} { return h.reached }

// Gone says whether the sender of an HTTP request died while its message waited. Such a message is
// dropped.
func (h *Held) Gone() bool {
	select {
	case <-h.gone:
		return true
	default:
		return false
	}
}

// Let lets the message go on. Only the first Let or Drop counts.
func (h *Held) Let() { h.once.Do(func() { h.decided <- true }) }

// Drop loses the message and ends its connection. Only the first Let or Drop counts.
func (h *Held) Drop() { h.once.Do(func() { h.decided <- false }) }

func (g *Gate) pass(ctx context.Context, name string) bool {
	g.mu.Lock()
	i := slices.IndexFunc(g.holds, func(h *Held) bool { return h.name == name })
	if i < 0 {
		g.mu.Unlock()
		return true
	}
	h := g.holds[i]
	g.holds = slices.Delete(g.holds, i, i+1)
	g.mu.Unlock()
	close(h.reached)
	select {
	case goes := <-h.decided:
		return goes
	case <-ctx.Done():
		close(h.gone)
		return false
	}
}

// Line is the proxy for lines of JSON.
type Line struct {
	listener net.Listener
	upstream string
	gate     *Gate
	life     context.Context
	end      context.CancelFunc
	running  sync.WaitGroup
}

// Lines starts a proxy to upstream, a TCP address, on a free port of 127.0.0.1.
func Lines(upstream string, gate *Gate) (*Line, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	l := &Line{listener: listener, upstream: upstream, gate: gate}
	l.life, l.end = context.WithCancel(context.Background())
	l.running.Go(l.accept)
	return l, nil
}

// Address is where the proxy listens.
func (l *Line) Address() string { return l.listener.Addr().String() }

// Close ends the proxy and each of its connections.
func (l *Line) Close() {
	l.end()
	_ = l.listener.Close()
	l.running.Wait()
}

func (l *Line) accept() {
	for {
		client, err := l.listener.Accept()
		if err != nil {
			return
		}
		l.running.Go(func() { l.serve(client) })
	}
}

func (l *Line) serve(client net.Conn) {
	defer func() { _ = client.Close() }()
	server, err := (&net.Dialer{}).DialContext(l.life, "tcp", l.upstream)
	if err != nil {
		return
	}
	defer func() { _ = server.Close() }()
	life, end := context.WithCancel(l.life)
	defer end()
	stop := context.AfterFunc(life, func() {
		_ = client.Close()
		_ = server.Close()
	})
	defer stop()
	var ways sync.WaitGroup
	for _, way := range [][2]net.Conn{{client, server}, {server, client}} {
		ways.Go(func() {
			defer end()
			l.carry(life, way[0], way[1])
		})
	}
	ways.Wait()
}

func (l *Line) carry(ctx context.Context, from, to net.Conn) {
	lines := bufio.NewReader(from)
	for {
		line, err := lines.ReadBytes('\n')
		if err != nil {
			return
		}
		var named struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(line, &named)
		if !l.gate.pass(ctx, named.Type) {
			return
		}
		if _, err := to.Write(line); err != nil {
			return
		}
	}
}

// HTTP is the proxy for HTTP requests.
type HTTP struct {
	listener  net.Listener
	server    *http.Server
	transport *http.Transport
	upstream  string
	gate      *Gate

	mu    sync.Mutex
	calls []Call
}

// Call is an answer that upstream gave through the proxy, whether or not the client got it.
type Call struct {
	At     time.Time
	Name   string
	Status int
}

// Requests starts a proxy to upstream, a TCP address, on a free port of 127.0.0.1. The Host of a
// request stays the one that the client wrote.
func Requests(upstream string, gate *Gate) (*HTTP, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	h := &HTTP{listener: listener, transport: &http.Transport{DisableCompression: true}, upstream: upstream, gate: gate}
	h.server = &http.Server{Handler: http.HandlerFunc(h.serve), ReadHeaderTimeout: time.Minute}
	go func() { _ = h.server.Serve(listener) }()
	return h, nil
}

// Address is where the proxy listens.
func (h *HTTP) Address() string { return h.listener.Addr().String() }

// Calls gives the answers of upstream, oldest first.
func (h *HTTP) Calls() []Call {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.calls)
}

// Close ends the proxy and each of its connections.
func (h *HTTP) Close() {
	_ = h.server.Close()
	h.transport.CloseIdleConnections()
}

func (h *HTTP) serve(w http.ResponseWriter, r *http.Request) {
	name := r.Method + " " + path.Base(r.URL.Path)
	body, err := io.ReadAll(r.Body)
	if err != nil || !h.gate.pass(r.Context(), name) {
		panic(http.ErrAbortHandler)
	}
	onward := r.Clone(context.WithoutCancel(r.Context()))
	onward.RequestURI, onward.URL.Scheme, onward.URL.Host = "", "http", h.upstream
	onward.Body, onward.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	response, answer, err := h.ask(onward)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	h.mu.Lock()
	h.calls = append(h.calls, Call{At: time.Now().UTC(), Name: name, Status: response.StatusCode})
	h.mu.Unlock()
	if !h.gate.pass(r.Context(), name+" answer") {
		panic(http.ErrAbortHandler)
	}
	for key, values := range response.Header {
		w.Header()[key] = values
	}
	w.WriteHeader(response.StatusCode)
	_, _ = w.Write(answer)
}

func (h *HTTP) ask(r *http.Request) (*http.Response, []byte, error) {
	response, err := h.transport.RoundTrip(r)
	if err != nil {
		return nil, nil, err
	}
	answer, err := io.ReadAll(response.Body)
	return response, answer, errors.Join(err, response.Body.Close())
}
