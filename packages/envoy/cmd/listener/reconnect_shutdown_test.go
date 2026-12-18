package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// listenerRelay stands between one listener and its NATS server, so a test can fail the link the
// ways a pod's link fails. arm holds one NATS request from the listener; drop closes every link,
// which nats.go reconnects through the same relay at once; cut closes them and refuses new ones
// for a while, an outage the listener reconnects in place after; sever closes them and refuses
// every new one for the rest of the test, which is how a bus that has gone away under the listener
// looks; freeze stops moving bytes in either direction with every socket left open, as a lost node
// or network leaves the server's side of the connection; cutConnection does the same to the
// connections that carry one client name alone and leaves the others, and dropConnection closes
// them; blackholeNew holds every connection opened after it before its first byte; dropRequests
// drops the requests one client name sends on a subject prefix; delay holds every byte from the
// server for a time before the listener reads it, a slow link. New connections forward normally.
// The relay reads the requests the listener sends, so a row can count those that name given KV
// keys, over every link (countRequests).
type listenerRelay struct {
	listener net.Listener
	target   string
	relayed  string
	ctx      context.Context
	done     chan struct{}
	closing  sync.Once
	// severed is read by relay before it dials the server, so a connection accepted after sever is
	// closed rather than relayed; it is atomic because relay runs on its own goroutine per
	// connection.
	severed atomic.Bool

	mu        sync.Mutex
	trigger   []byte
	holdAfter int
	// hook is what pause armed: it runs once, on the relay's own goroutine, before the bytes
	// completing hookAfter matches of hookTrigger reach the server, and is cleared as it runs.
	hook        func()
	hookTrigger []byte
	hookAfter   int
	links       []*listenerRelayLink
	// refuseUntil is when a cut ends: a connection the relay accepts before it is closed at once,
	// as a refused dial would be.
	refuseUntil time.Time
	// gate is nil while the relay moves bytes and open while it is frozen: every copy waits for it
	// to close, which thawing does.
	gate chan struct{}
	// cuts holds one open gate per client name cutConnection cut: every copy of a connection under
	// that name waits for it to close, which healing does.
	cuts map[string]chan struct{}
	// blackhole, while open, holds every connection the listener opens from then on before its
	// first byte in either direction, as a route that drops packets leaves a dial: the TCP
	// connection is accepted, and nats.go waits out its connect timeout for an INFO that never
	// comes (blackholeNew).
	blackhole chan struct{}
	// drops holds, per client name, the subject prefix of the requests the relay drops on that
	// name's connections (dropRequests).
	drops map[string]string
	// latency is how long each byte from the server waits before the listener may read it.
	latency time.Duration
	// counted is the keys countRequests counts the requests to, nil while it counts none, and
	// requests is what it counted so far, in the order the relay forwarded them.
	counted  map[string]bool
	requests []listenerRelayRequest

	swallowed chan struct{}
}

type listenerRelayLink struct {
	client, server net.Conn
	held           []byte // bytes from the triggering occurrence on
	seen           []byte
	// frames reads what the listener sends on this link, frame by frame, for countRequests.
	frames listenerRelayFrames
	// name is the client name the link's CONNECT frame carries, empty until the relay has read it,
	// and connect what the listener has sent until then.
	nameMu  sync.Mutex
	name    string
	connect []byte
	// pending is what the listener has sent that does not yet make a whole protocol frame
	// (forward).
	pending []byte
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
		// Waiting before the read as well as before the write leaves a frozen or cut connection's
		// sockets as a lost node leaves them: the relay never reads the listener's close, so the
		// server keeps the connection, and with it the durable's push binding.
		r.pass(link)
		n, err := client.Read(buffer)
		if n > 0 {
			// A connection opened under a name that is cut is closed at its CONNECT frame, as a
			// refused dial is, so nats.go's reconnects never land.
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

// toClient copies what the server sends to the listener, each read held for the relay's latency
// as it was when the read came, in order, and none while the relay is frozen or the link's
// connection is cut. When the server's side ends, what was read is still written, then the
// listener's side is closed.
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
			if _, err := client.Write(c.data); err != nil {
				// Keep draining, so the read below never blocks on a full channel.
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
			chunks <- chunk{data: bytes.Clone(buffer[:n]), due: time.Now().Add(latency)}
		}
		if err != nil {
			return
		}
	}
}

// shouldSwallow stops forwarding at the read that completes the trigger. It keeps the
// bytes from the triggering occurrence and appends later reads.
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

// arm starts a new trigger count on each link. A link that reaches occurrence stops
// forwarding client traffic. An occurrence of zero disarms the hold on links still forwarding.
func (r *listenerRelay) arm(trigger string, occurrence int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.trigger = []byte(trigger)
	r.holdAfter = occurrence
	if occurrence == 0 {
		r.trigger = nil
	}
	for _, link := range r.links {
		link.seen = nil
	}
}

// pause holds the protocol line completing the occurrence'th match of trigger, runs hook, and
// then forwards that line. It is how a test lands a write of its own in the middle of a request
// the listener is making: the write a hook makes is already in the bucket when the held call
// reaches the server, with nothing timed and nothing slept. The hook runs on the relay's
// goroutine with this relay's lock held, so it must reach the server over a connection of its
// own and call nothing on the relay. Like arm, it starts the count from here, and it runs once.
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

// sent reads data, bytes the relay is about to forward from the listener to the server on link, as
// the frames of the NATS client protocol (listenerRelayFrames), and records each request among
// them that countRequests counts.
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

// drop closes the live links and disarms the hold so reconnects forward normally.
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

// freeze stops the relay moving bytes in either direction, every socket left open, and returns the
// func that thaws it, which runs once however often it is called. What either side sent meanwhile
// is delivered, in order, once the relay thaws.
func (r *listenerRelay) freeze() func() {
	r.mu.Lock()
	if r.gate == nil {
		r.gate = make(chan struct{})
	}
	gate := r.gate
	r.mu.Unlock()
	return sync.OnceFunc(func() {
		r.mu.Lock()
		owned := r.gate == gate
		if owned {
			r.gate = nil
		}
		r.mu.Unlock()
		if owned {
			close(gate)
		}
	})
}

// delay holds every byte the server sends for d before the listener may read it, from the next
// read on.
func (r *listenerRelay) delay(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.latency = d
}

// cut drops every link and refuses each new one for d, after which the listener's reconnect, which
// nats.go retries about once a second, lands on the same server again.
func (r *listenerRelay) cut(d time.Duration) {
	r.mu.Lock()
	r.refuseUntil = time.Now().Add(d)
	r.mu.Unlock()
	r.drop()
}

// cutConnection takes the listener's connection named name down and keeps it down: the relay
// stops moving its bytes in either direction, every socket left open as a lost node leaves them,
// and closes each connection the listener opens under that name from its CONNECT frame on, as a
// refused dial does, so nats.go's reconnects never land. The listener's other connections are
// untouched: a holder whose receive connection is lost while its lease connection renews on is the
// fault it answers. The returned func heals it, however often it is called.
func (r *listenerRelay) cutConnection(name string) (heal func()) {
	r.mu.Lock()
	if r.cuts == nil {
		r.cuts = map[string]chan struct{}{}
	}
	gate, cutting := r.cuts[name]
	if !cutting {
		gate = make(chan struct{})
		r.cuts[name] = gate
	}
	r.mu.Unlock()
	return sync.OnceFunc(func() {
		r.mu.Lock()
		owned := r.cuts[name] == gate
		if owned {
			delete(r.cuts, name)
		}
		r.mu.Unlock()
		if owned {
			close(gate)
		}
	})
}

// dropConnection closes every connection the listener holds under name and every one it opens
// under that name from its CONNECT frame on, as a server that went away does: the listener reads
// each close at once and reconnects, and its reconnects land only once the returned func heals the
// name (cutConnection). The listener's other connections are untouched.
func (r *listenerRelay) dropConnection(name string) (heal func()) {
	heal = r.cutConnection(name)
	r.mu.Lock()
	links := slices.Clone(r.links)
	r.mu.Unlock()
	for _, link := range links {
		if link.connection() != name {
			continue
		}
		_ = link.client.Close()
		r.mu.Lock()
		server := link.server
		r.mu.Unlock()
		if server != nil {
			_ = server.Close()
		}
	}
	return heal
}

// blackholeNew holds every connection the listener opens from now on before its first byte, until
// the returned func runs (pass). Connections already open are untouched.
func (r *listenerRelay) blackholeNew() (heal func()) {
	hole := make(chan struct{})
	r.mu.Lock()
	r.blackhole = hole
	r.mu.Unlock()
	return sync.OnceFunc(func() {
		r.mu.Lock()
		if r.blackhole == hole {
			r.blackhole = nil
		}
		r.mu.Unlock()
		close(hole)
	})
}

// dropRequests drops, from now on, every PUB or HPUB frame the listener sends on a connection
// named name whose subject starts with prefix, as a server that never answers those requests
// leaves them: the requester waits out its own timeout. Every other frame passes. The returned
// func stops the dropping, however often it is called.
func (r *listenerRelay) dropRequests(name, prefix string) (stop func()) {
	r.mu.Lock()
	if r.drops == nil {
		r.drops = map[string]string{}
	}
	r.drops[name] = prefix
	r.mu.Unlock()
	return sync.OnceFunc(func() {
		r.mu.Lock()
		if r.drops[name] == prefix {
			delete(r.drops, name)
		}
		r.mu.Unlock()
	})
}

// dropFor is the subject prefix dropped on connections named name, empty when none is.
func (r *listenerRelay) dropFor(name string) string {
	if name == "" {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.drops[name]
}

// forward takes what the listener sent and returns the whole protocol frames of it to send on,
// without each PUB or HPUB frame whose subject starts with drop when drop is not empty. A frame
// not yet whole waits in pending for the rest, so the frames stay whole whenever dropping starts.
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

// countRequests counts each request the listener sends from now on, over every link, that names
// one of keys, KV key subjects `$KV.<bucket>.<key>` (listenerRelayRequestKey), until the returned
// func is called, which stops the count and returns what it counted in the order the relay
// forwarded it. A request is counted once its last byte has passed and before the server has it,
// so a request the listener sends only on another's answer is counted after that one, whichever
// connection each went out on.
func (r *listenerRelay) countRequests(keys ...string) (stop func() []listenerRelayRequest) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.counted = make(map[string]bool, len(keys))
	for _, key := range keys {
		r.counted[key] = true
	}
	r.requests = nil
	return func() []listenerRelayRequest {
		r.mu.Lock()
		defer r.mu.Unlock()
		counted := r.requests
		r.counted, r.requests = nil, nil
		return counted
	}
}

// pass waits while the relay is frozen or link's connection is cut, or, for a connection whose
// CONNECT frame has not named it yet, while a blackhole is open (blackholeNew), and returns at
// once once it is thawed and healed, or the relay is closed.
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

// frozen is the open gate of a freeze, nil while the relay moves bytes.
func (r *listenerRelay) frozen() chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.gate
}

// cutGate is the open gate of a cut connection name, nil while connections under that name pass.
func (r *listenerRelay) cutGate(name string) chan struct{} {
	if name == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cuts[name]
}

// named records what the listener has sent on l until its CONNECT frame names the client, and
// reports that name and whether this read is the one that completed it.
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

// connection is the client name of l's connection, empty until its CONNECT frame was read.
func (l *listenerRelayLink) connection() string {
	l.nameMu.Lock()
	defer l.nameMu.Unlock()
	return l.name
}

// listenerRelayConnectName reads the client name out of a CONNECT frame's JSON.
var listenerRelayConnectName = regexp.MustCompile(`"name":"([^"]*)"`)

// sever drops every live link as drop does and refuses every connection accepted after it, so the
// client's reconnect (MaxReconnect -1, internal/bus's options) never completes and the bus stays
// unreachable for the rest of the test. drop alone leaves the relay forwarding, which is what a
// reconnect through the same relay needs, and cut refuses connections only for a while.
func (r *listenerRelay) sever() {
	r.severed.Store(true)
	r.drop()
}

// close stops accepting clients and severs the remaining links (sever).
func (r *listenerRelay) close() {
	r.closing.Do(func() {
		close(r.done)
		_ = r.listener.Close()
	})
	r.sever()
}

// listenerRelayRequest is one request countRequests counted: the subject the listener sent it on,
// and the KV key subject it names (listenerRelayRequestKey).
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

// listenerRelayRequestKey is the KV key subject, `$KV.<bucket>.<key>`, that a request on subject
// with body names, or "" for a request that names none. A put, an update and a delete are
// published on it; a direct get of a key's newest entry names it after the stream
// (`$JS.API.DIRECT.GET.KV_<bucket>.$KV.<bucket>.<key>`, bus.KeyValue.Get); and a stream message
// get, which the stream's leader answers (`$JS.API.STREAM.MSG.GET.KV_<bucket>`,
// bus.KeyValue.NewestFromLeader), and a direct get on the stream alone name it in their body, as
// last_by_subj. A consumer's create, a stream's info, an acknowledgement, a flow control reply and
// a core NATS publish name none.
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

// listenerRelayKeyInBody reports whether a request on subject names the key it reads in its body
// rather than in its subject (listenerRelayRequestKey): a stream message get, and a direct get on
// the stream alone.
func listenerRelayKeyInBody(subject string) bool {
	if strings.HasPrefix(subject, "$JS.API.STREAM.MSG.GET.") {
		return true
	}
	stream, direct := strings.CutPrefix(subject, "$JS.API.DIRECT.GET.")
	return direct && !strings.Contains(stream, ".")
}

// listenerRelayFrames reads the NATS client protocol a listener sends on one link, so the relay can
// tell the requests it forwards apart (countRequests). nats.go sends a request as a PUB, or as an
// HPUB where it carries headers (the expected revision of a conditional KV write): a control line
// naming the subject, the reply subject and the payload's size, then the payload and a CRLF. Every
// other line it sends - CONNECT, SUB, UNSUB, PING, PONG - carries no payload. A frame can span
// reads, so what one read leaves unfinished, the control line so far or the payload still to come,
// is kept for the next.
type listenerRelayFrames struct {
	line []byte
	// subject, headers and rest are those of the PUB or HPUB whose payload is still to come: its
	// subject, the header bytes that open its payload, and the payload bytes and CRLF not read yet.
	// payload is that payload so far, kept only where keep says the request names its key there
	// (listenerRelayKeyInBody).
	subject string
	headers int
	rest    int
	keep    bool
	payload []byte
}

// read takes data, the link's next bytes, and calls sent with the subject and the body of each PUB
// or HPUB that data completes, a body nil where it was not kept.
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

// control reads one control line: a PUB (`PUB <subject> [reply] <size>`) or an HPUB (`HPUB
// <subject> [reply] <header size> <total size>`) starts its payload, and any other line is whole as
// it stands.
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

// body is the kept payload of the frame just read, without its headers and its closing CRLF, or nil
// where none was kept.
func (f *listenerRelayFrames) body() []byte {
	end := len(f.payload) - len("\r\n")
	if !f.keep || f.headers > end {
		return nil
	}
	return f.payload[f.headers:end]
}

// During the first roll onto the lease, a reconnect can interrupt the new pod's read of the durable
// while it waits out a pre-lease build's binding. The reconnect must leave the wait to go on, keep
// the role lane forwarding, log no error, and then a SIGTERM is an ordered shutdown that leaves the
// old build's binding alone.
func TestListenerReconnectWhileWaitingOutABindingShutsDownAfterForwardingRoles(t *testing.T) {
	t.Parallel()
	const (
		machineID = "reconnect-bind-sigterm"
		holderID  = "ses_reconnect_bind_sigterm_holder"
		role      = "reconnect-bind-sigterm-role"
		messages  = 2
	)
	uri := testnats.URL(t)
	relay := startListenerRelay(t, uri)
	_, durable := durableHeldElsewhere(t, uri, "listener-"+machineID)
	listener := startListenerProcess(t, promptListenerBinary(t), relay.relayed, machineID)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's output:\n%s", listener.Output.String())
		}
	})
	listener.WaitForOutput(t, "durable is push-bound by a subscriber without the lease; waiting for its binding to end")
	ctx := testwait.Context(t)

	holder, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect holder: %v", err)
	}
	t.Cleanup(holder.Close)
	for _, route := range []struct{ path, body string }{
		{"/v1/interests/subscribe", consumerRegistration(holderID, "epoch-1")},
		{"/v1/roles/set", `{"session_id":"` + holderID + `","role":"` + role + `"}`},
	} {
		if status, answer := callListenerWithinTest(t, ctx, listener.port, http.MethodPost, route.path, route.body); status != http.StatusOK {
			t.Fatalf("%s: status %d: %s", route.path, status, answer)
		}
	}
	frames := make(chan *natsgo.Msg, 256)
	subscription, err := holder.Conn.ChanSubscribe(contracts.LegacyAgentSubject(holderID), frames)
	if err != nil {
		t.Fatalf("subscribe as %s: %v", holderID, err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	flushCtx, release := clock.WithShownDeadline(ctx)
	defer release()
	if err := holder.Conn.FlushWithContext(flushCtx); err != nil {
		t.Fatalf("flush the subscription as %s: %v", holderID, err)
	}

	relay.arm("$JS.API.CONSUMER.INFO.", 2)
	testwait.Receive(t, "the listener's durable read to reach the controlled relay", relay.swallowed)
	// One read is interrupted. drop disarms the relay too: left armed, it would swallow the
	// reconnected link as well, as soon as the wait's once-a-second polls of the durable reached the
	// count again, and with it the role lane's traffic.
	relay.drop()
	// The lease's own connection goes through the relay too and logs its reconnect under
	// "envoy-listener-lease"; the role lane holds a connection of its own (bus.ConnectRoleLane),
	// which reconnects and sends its subscription again beside the main client's. The main client
	// is named `envoy-listener <instance>` (connectListenerBus), which slog quotes for its space.
	listener.WaitForOutput(t, `envoy nats reconnected name="envoy-listener `, "envoy nats reconnected name=envoy-role-lane ")
	output := listener.Output.String()
	if line := firstErrorLine(output); line != "" {
		t.Fatalf("the reconnect during the wait logged ERROR: %s", line)
	}
	if strings.Contains(output, "durable receiving") {
		t.Fatalf("the listener received the durable the old build holds:\n%s", output)
	}

	publisher := testnats.Connect(t, uri)
	defer publisher.Close()
	for index := range messages {
		id := strconv.Itoa(index)
		item := contracts.Envelope{
			EventID:        "evt-reconnect-bind-sigterm-" + id,
			Source:         "agent",
			SourceEventID:  "source-reconnect-bind-sigterm",
			Topic:          contracts.RoleTopicPrefix + role,
			DedupeKey:      "reconnect-bind-sigterm-" + id,
			IssuedAt:       contracts.NowMillis(),
			PayloadSummary: "role message during reconnect",
			TraceID:        "trace-reconnect-bind-sigterm",
		}
		data, err := json.Marshal(item)
		if err != nil {
			t.Fatalf("marshal role message %d: %v", index, err)
		}
		if err := publisher.Publish(item.Topic, data); err != nil {
			t.Fatalf("publish role message %d: %v", index, err)
		}
	}
	if err := publisher.FlushWithContext(flushCtx); err != nil {
		t.Fatalf("flush role messages: %v", err)
	}
	for received := range messages {
		msg := testwait.Receive(t, fmt.Sprintf("the listener to forward role message %d of %d during the reconnect", received+1, messages), frames)
		var frame contracts.Envelope
		if err := json.Unmarshal(msg.Data, &frame); err != nil {
			t.Fatalf("decode role message %d: %v", received, err)
		}
		if !strings.HasPrefix(frame.DedupeKey, roleForwardDedupePrefix) {
			t.Fatalf("role message %d forwarded with dedupe key %q, want %s prefix", received, frame.DedupeKey, roleForwardDedupePrefix)
		}
	}

	listener.Terminate(t)
	listener.WaitExit(t, "SIGTERM during the wait for the binding")
	output = listener.Output.String()
	for _, line := range []string{"received signal, shutting down", "envoy-listener shutdown complete"} {
		if !strings.Contains(output, line) {
			t.Fatalf("the listener did not log %q:\n%s", line, output)
		}
	}
	if line := firstErrorLine(output); line != "" {
		t.Fatalf("the ordered SIGTERM shutdown logged ERROR: %s", line)
	}
	// The relay holds nothing after the drop, so the drain reaches the server. A drain that ended on
	// a reconnecting connection is reported at WARN only, which the ERROR check above cannot see.
	if strings.Contains(output, "nats drain error") {
		t.Fatalf("the ordered SIGTERM shutdown did not drain the main client:\n%s", output)
	}
	if !durable.IsValid() {
		t.Fatal("the old build's durable subscription was lost when the new pod stopped")
	}
}

// callListenerWithinTest sends a request with the shared wait's context so a listener that
// stops answering cannot hold the test past the point where its other waits give up.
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
