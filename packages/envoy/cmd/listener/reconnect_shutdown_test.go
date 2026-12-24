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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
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

func (r *listenerRelay) delay(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.latency = d
}

func (r *listenerRelay) holds(fragment string) (held int, found bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, link := range r.links {
		held += len(link.held)
		found = found || bytes.Contains(link.held, []byte(fragment))
	}
	return held, found
}

// holdClientWrite leaves the matching chunk in the relay, before its client socket write.
func (r *listenerRelay) holdClientWrite(connection, marker string) (<-chan struct{}, func()) {
	gate := &listenerWriteGate{connection: connection, marker: []byte(marker), reached: make(chan struct{}), release: make(chan struct{})}
	r.writeGate.Store(gate)
	return gate.reached, sync.OnceFunc(func() {
		r.writeGate.CompareAndSwap(gate, nil)
		close(gate.release)
	})
}

func (r *listenerRelay) cut(d time.Duration) {
	r.mu.Lock()
	r.refuseUntil = time.Now().Add(d)
	r.mu.Unlock()
	r.drop()
}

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
	relay.drop()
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
	if strings.Contains(output, "nats drain error") {
		t.Fatalf("the ordered SIGTERM shutdown did not drain the main client:\n%s", output)
	}
	if !durable.IsValid() {
		t.Fatal("the old build's durable subscription was lost when the new pod stopped")
	}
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
