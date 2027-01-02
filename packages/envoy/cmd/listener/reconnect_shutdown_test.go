package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

type listenerRelay struct {
	listener net.Listener
	target   string
	relayed  string
	ctx      context.Context
	done     chan struct{}
	closing  sync.Once
	severed  atomic.Bool

	mu          sync.Mutex
	trigger     []byte
	holdAfter   int
	hook        func()
	hookTrigger []byte
	hookAfter   int
	links       []*listenerRelayLink
	refuseUntil time.Time
	gate        chan struct{}
	cuts        map[string]chan struct{}
	blackhole   chan struct{}
	drops       map[string]string
	latency     time.Duration
	counted     map[string]bool
	requests    []listenerRelayRequest

	swallowed chan struct{}
	writeGate atomic.Pointer[listenerWriteGate]
}

type listenerWriteGate struct {
	connection string
	marker     []byte
	reached    chan struct{}
	release    chan struct{}
}

type listenerRelayLink struct {
	client, server net.Conn
	held           []byte
	seen           []byte
	frames         listenerRelayFrames
	nameMu         sync.Mutex
	name           string
	connect        []byte
	pending        []byte
}

func startListenerRelay(t *testing.T, uri string) *listenerRelay {
	t.Helper()
	server, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("parse NATS URL %q: %v", uri, err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for relay: %v", err)
	}
	relayed := *server
	relayed.Host = listener.Addr().String()
	relay := &listenerRelay{
		listener:  listener,
		target:    server.Host,
		relayed:   relayed.String(),
		ctx:       testwait.Context(t),
		done:      make(chan struct{}),
		swallowed: make(chan struct{}, 1),
	}
	t.Cleanup(relay.close)
	go relay.serve()
	return relay
}

func (r *listenerRelay) serve() {
	for {
		client, err := r.listener.Accept()
		if err != nil {
			return
		}
		go r.relay(client)
	}
}

func (r *listenerRelay) relay(client net.Conn) {
	r.mu.Lock()
	if r.severed.Load() {
		r.mu.Unlock()
		_ = client.Close()
		return
	}
	link := &listenerRelayLink{client: client}
	if time.Now().Before(r.refuseUntil) {
		r.mu.Unlock()
		_ = client.Close()
		return
	}
	r.links = append(r.links, link)
	r.mu.Unlock()
	server, err := (&net.Dialer{}).DialContext(r.ctx, "tcp", r.target)
	if err != nil {
		_ = client.Close()
		return
	}
	r.mu.Lock()
	link.server = server
	r.mu.Unlock()
	go r.toClient(link, client, server)
	defer func() { _ = server.Close() }()

	buffer := make([]byte, 32*1024)
	for {
		r.pass(link)
		n, err := client.Read(buffer)
		if n > 0 {
			if name, learned := link.named(buffer[:n]); learned && r.cutGate(name) != nil {
				return
			}
		}
		if n > 0 && !r.shouldSwallow(link, buffer[:n]) {
			r.pass(link)
			if out := link.forward(buffer[:n], r.dropFor(link.connection())); len(out) > 0 {
				r.sent(link, out)
				if _, writeErr := server.Write(out); writeErr != nil {
					return
				}
			}
		}
		if err != nil {
			return
		}
	}
}

func (r *listenerRelay) toClient(link *listenerRelayLink, client, server net.Conn) {
	type chunk struct {
		data []byte
		due  time.Time
	}
	chunks := make(chan chunk, 1024)
	go func() {
		defer func() { _ = client.Close() }()
		failed := false
		for c := range chunks {
			if failed {
				continue
			}
			if wait := time.Until(c.due); wait > 0 {
				select {
				case <-time.After(wait):
				case <-r.done:
				}
			}
			r.pass(link)
			if gate := r.writeGate.Load(); gate != nil &&
				link.connection() == gate.connection && bytes.Contains(c.data, gate.marker) &&
				r.writeGate.CompareAndSwap(gate, nil) {
				close(gate.reached)
				select {
				case <-gate.release:
				case <-r.done:
					return
				}
			}
			if _, err := client.Write(c.data); err != nil {
				failed = true
			}
		}
	}()
	defer close(chunks)
	buffer := make([]byte, 32*1024)
	for {
		r.pass(link)
		n, err := server.Read(buffer)
		if n > 0 {
			r.mu.Lock()
			latency := r.latency
			r.mu.Unlock()
			select {
			case chunks <- chunk{data: bytes.Clone(buffer[:n]), due: time.Now().Add(latency)}:
			case <-r.done:
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (r *listenerRelay) shouldSwallow(link *listenerRelayLink, data []byte) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if link.held != nil {
		link.held = append(link.held, data...)
		return true
	}
	if r.trigger == nil && r.hook == nil {
		return false
	}
	link.seen = append(link.seen, data...)
	if r.hook != nil && bytes.Count(link.seen, r.hookTrigger) >= r.hookAfter {
		hook := r.hook
		r.hook = nil
		hook()
	}
	if r.holdAfter == 0 || bytes.Count(link.seen, r.trigger) < r.holdAfter {
		return false
	}
	end := 0
	for range r.holdAfter {
		end += bytes.Index(link.seen[end:], r.trigger) + len(r.trigger)
	}
	link.held = link.seen[end-len(r.trigger):]
	link.seen = nil
	select {
	case r.swallowed <- struct{}{}:
	default:
	}
	return true
}

func (r *listenerRelay) pause(trigger string, occurrence int, hook func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hookTrigger = []byte(trigger)
	r.hookAfter = occurrence
	r.hook = hook
	for _, link := range r.links {
		link.seen = nil
	}
}

func (r *listenerRelay) sent(link *listenerRelayLink, data []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	link.frames.read(data, func(subject string, body []byte) {
		if r.counted == nil {
			return
		}
		if key := listenerRelayRequestKey(subject, body); r.counted[key] {
			r.requests = append(r.requests, listenerRelayRequest{subject: subject, key: key})
		}
	})
}

func (r *listenerRelay) drop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.trigger = nil
	r.holdAfter = 0
	for _, link := range r.links {
		_ = link.client.Close()
		if link.server != nil {
			_ = link.server.Close()
		}
	}
	r.links = nil
}

func (r *listenerRelay) dropFor(name string) string {
	if name == "" {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.drops[name]
}

func (l *listenerRelayLink) forward(data []byte, drop string) []byte {
	l.nameMu.Lock()
	defer l.nameMu.Unlock()
	l.pending = append(l.pending, data...)
	var out []byte
	for {
		end := bytes.Index(l.pending, []byte("\r\n"))
		if end < 0 {
			return out
		}
		size := end + 2
		fields := strings.Fields(string(l.pending[:end]))
		if len(fields) >= 3 && (strings.EqualFold(fields[0], "PUB") || strings.EqualFold(fields[0], "HPUB")) {
			total, err := strconv.Atoi(fields[len(fields)-1])
			if err == nil {
				size += total + 2
			}
			if len(l.pending) < size {
				return out
			}
			if drop != "" && strings.HasPrefix(fields[1], drop) {
				l.pending = l.pending[size:]
				continue
			}
		}
		out = append(out, l.pending[:size]...)
		l.pending = l.pending[size:]
	}
}

func (r *listenerRelay) pass(link *listenerRelayLink) {
	var hole chan struct{}
	if link.connection() == "" {
		r.mu.Lock()
		hole = r.blackhole
		r.mu.Unlock()
	}
	for _, gate := range []chan struct{}{hole, r.frozen(), r.cutGate(link.connection())} {
		if gate == nil {
			continue
		}
		select {
		case <-gate:
		case <-r.done:
			return
		}
	}
}

func (r *listenerRelay) frozen() chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.gate
}

func (r *listenerRelay) cutGate(name string) chan struct{} {
	if name == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cuts[name]
}

func (l *listenerRelayLink) named(data []byte) (string, bool) {
	l.nameMu.Lock()
	defer l.nameMu.Unlock()
	if l.name != "" {
		return l.name, false
	}
	l.connect = append(l.connect, data...)
	match := listenerRelayConnectName.FindSubmatch(l.connect)
	if match == nil {
		return "", false
	}
	l.name, l.connect = string(match[1]), nil
	return l.name, true
}

func (l *listenerRelayLink) connection() string {
	l.nameMu.Lock()
	defer l.nameMu.Unlock()
	return l.name
}

var listenerRelayConnectName = regexp.MustCompile(`"name":"([^"]*)"`)

func (r *listenerRelay) sever() {
	r.severed.Store(true)
	r.drop()
}

func (r *listenerRelay) close() {
	r.closing.Do(func() {
		close(r.done)
		_ = r.listener.Close()
	})
	r.sever()
}

type listenerRelayRequest struct {
	subject, key string
}

// String is the request's subject, and the key its body names where the subject does not.
func (q listenerRelayRequest) String() string {
	if strings.Contains(q.subject, q.key) {
		return q.subject
	}
	return q.subject + " (last_by_subj " + q.key + ")"
}

func listenerRelayRequestKey(subject string, body []byte) string {
	if strings.HasPrefix(subject, "$KV.") {
		return subject
	}
	if stream, direct := strings.CutPrefix(subject, "$JS.API.DIRECT.GET."); direct {
		if _, key, named := strings.Cut(stream, "."); named {
			return key
		}
	}
	if !listenerRelayKeyInBody(subject) {
		return ""
	}
	var request struct {
		LastBySubject string `json:"last_by_subj"`
	}
	if json.Unmarshal(body, &request) != nil {
		return ""
	}
	return request.LastBySubject
}

func listenerRelayKeyInBody(subject string) bool {
	if strings.HasPrefix(subject, "$JS.API.STREAM.MSG.GET.") {
		return true
	}
	stream, direct := strings.CutPrefix(subject, "$JS.API.DIRECT.GET.")
	return direct && !strings.Contains(stream, ".")
}

type listenerRelayFrames struct {
	line    []byte
	subject string
	headers int
	rest    int
	keep    bool
	payload []byte
}

func (f *listenerRelayFrames) read(data []byte, sent func(subject string, body []byte)) {
	for len(data) > 0 {
		if f.rest > 0 {
			n := min(f.rest, len(data))
			if f.keep {
				f.payload = append(f.payload, data[:n]...)
			}
			f.rest -= n
			data = data[n:]
			if f.rest == 0 {
				sent(f.subject, f.body())
				f.subject, f.payload = "", nil
			}
			continue
		}
		end := bytes.IndexByte(data, '\n')
		if end < 0 {
			f.line = append(f.line, data...)
			return
		}
		f.line = append(f.line, data[:end]...)
		data = data[end+1:]
		f.control(string(bytes.TrimSuffix(f.line, []byte("\r"))))
		f.line = f.line[:0]
	}
}

func (f *listenerRelayFrames) control(line string) {
	fields := strings.Fields(line)
	if len(fields) < 3 {
		return
	}
	var headers, total int
	var err error
	switch strings.ToUpper(fields[0]) {
	case "PUB":
		total, err = strconv.Atoi(fields[len(fields)-1])
	case "HPUB":
		if len(fields) < 4 {
			return
		}
		if headers, err = strconv.Atoi(fields[len(fields)-2]); err == nil {
			total, err = strconv.Atoi(fields[len(fields)-1])
		}
	default:
		return
	}
	if err != nil {
		return
	}
	f.subject, f.headers, f.rest, f.keep = fields[1], headers, total+len("\r\n"), listenerRelayKeyInBody(fields[1])
}

func (f *listenerRelayFrames) body() []byte {
	end := len(f.payload) - len("\r\n")
	if !f.keep || f.headers > end {
		return nil
	}
	return f.payload[f.headers:end]
}

func callListenerWithinTest(t *testing.T, ctx context.Context, port int, method, path, body string) (int, string) {
	t.Helper()
	return do(t, listenerRequest(t, ctx, port, method, path, body))
}

func firstErrorLine(output string) string {
	for line := range strings.SplitSeq(output, "\n") {
		if errorLine.MatchString(line) {
			return line
		}
	}
	return ""
}
