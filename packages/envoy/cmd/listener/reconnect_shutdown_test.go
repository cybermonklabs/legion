package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// listenerRelay can withhold client traffic after a trigger, drop the links so the clients
// reconnect through the same relay, and replay the held request through a test connection.
// cut instead refuses new connections for the rest of the test. withholdEach keeps single
// requests from the server and forwards the rest of the link's traffic.
type listenerRelay struct {
	listener net.Listener
	target   string
	relayed  string
	ctx      context.Context
	// severed is read by relay before it dials the server, so a connection accepted after cut is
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
	heldBy      *listenerRelayLink // first link to swallow traffic in this arm
	// withheldTrigger is what withholdEach armed: each later whole client operation that begins
	// with it is kept from the server for the rest of the test, and withheld counts them.
	withheldTrigger []byte
	withheld        int

	swallowed chan struct{}
}

type listenerRelayLink struct {
	client, server net.Conn
	held           []byte // bytes from the triggering occurrence on
	seen           []byte
	// operation is the client's bytes since the end of its last whole protocol operation
	// (natsOperationLength), and sent how many of them went to the server. The boundaries are
	// tracked from the link's first byte, so a withholdEach armed mid-stream starts at one.
	operation []byte
	sent      int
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
	go func() {
		_, _ = io.Copy(client, server)
		_ = client.Close()
	}()
	defer func() { _ = server.Close() }()

	buffer := make([]byte, 32*1024)
	for {
		n, err := client.Read(buffer)
		if n > 0 && !r.shouldSwallow(link, buffer[:n]) {
			if out := r.forwardable(link, buffer[:n]); len(out) > 0 {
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

// forwardable is what goes on to the server now of data, a read of the client's that
// shouldSwallow passed. With no withholdEach armed it is data as it came. Once one is armed, each
// whole protocol operation that begins with its trigger is counted and never sent, and the start
// of an operation not yet whole waits for the read that completes it; an operation that had begun
// to go out before the arm goes out whole.
func (r *listenerRelay) forwardable(link *listenerRelayLink, data []byte) []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	link.operation = append(link.operation, data...)
	if r.withheldTrigger == nil {
		for size := natsOperationLength(link.operation); size > 0; size = natsOperationLength(link.operation) {
			link.operation = link.operation[size:]
		}
		link.sent = len(link.operation)
		return data
	}
	var out []byte
	for size := natsOperationLength(link.operation); size > 0; size = natsOperationLength(link.operation) {
		operation := link.operation[:size]
		switch {
		case link.sent > 0:
			out = append(out, operation[link.sent:]...)
		case bytes.HasPrefix(operation, r.withheldTrigger):
			r.withheld++
		default:
			out = append(out, operation...)
		}
		link.operation, link.sent = link.operation[size:], 0
	}
	if link.sent > 0 {
		out = append(out, link.operation[link.sent:]...)
		link.sent = len(link.operation)
	}
	return out
}

// natsOperationLength is the length of the whole client protocol operation stream begins with,
// or 0 while stream holds none yet: a line through its CR LF and, for PUB and HPUB, the payload
// the line's last field sizes and that payload's CR LF.
func natsOperationLength(stream []byte) int {
	line, _, whole := bytes.Cut(stream, []byte("\r\n"))
	if !whole {
		return 0
	}
	length := len(line) + 2
	if !bytes.HasPrefix(line, []byte("PUB ")) && !bytes.HasPrefix(line, []byte("HPUB ")) {
		return length
	}
	fields := bytes.Fields(line)
	size, err := strconv.Atoi(string(fields[len(fields)-1]))
	if err != nil || size < 0 {
		return length
	}
	if len(stream) < length+size+2 {
		return 0
	}
	return length + size + 2
}

// withholdEach keeps from the server, for the rest of the test, each later whole operation of a
// client of the relay that begins with trigger, and forwards the rest of the link's traffic as it
// comes. Unlike arm, it holds nothing else, so the client's pings and its other requests still
// reach the server and the client never finds the link stale.
func (r *listenerRelay) withholdEach(trigger string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.withheldTrigger = []byte(trigger)
}

// withheldCount is how many operations withholdEach has kept from the server.
func (r *listenerRelay) withheldCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.withheld
}

// shouldSwallow stops forwarding at the read that completes the trigger. It keeps the
// bytes from the triggering occurrence and appends later reads. release uses the first such link.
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
	if r.heldBy == nil {
		r.heldBy = link
	}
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
	r.heldBy = nil
	for _, link := range r.links {
		link.seen = nil
	}
}

// durableLookup is the start of the request a client sends to look up consumer, the listener's
// durable on the stream: the startup check, each bind and each recovery's restore of the bind
// send it.
func durableLookup(consumer string) string {
	return "PUB $JS.API.CONSUMER.INFO." + bus.Stream + "." + consumer + " "
}

// watchDurable counts the listener's durable lookups from startup without holding any.
func (r *listenerRelay) watchDurable(consumer string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.trigger = []byte(durableLookup(consumer))
}

// holdNextBind arms the second lookup of a bind. The startup check is lookup 1, then each
// attempt checks the durable before registering its bind and looking it up again. Counting
// from startup keeps the pair aligned even if the first lookup of a retry has already passed.
func (r *listenerRelay) holdNextBind(t *testing.T) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, link := range r.links {
		if seen := bytes.Count(link.seen, r.trigger); seen >= 3 {
			r.holdAfter = seen + 1 + seen%2 // next odd-numbered lookup
			return
		}
	}
	t.Fatal("relay did not see the startup lookup and the first durable bind's two lookups")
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

// drop closes the live links and disarms the hold so reconnects forward normally. It keeps
// the already held bytes for release.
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

// heldRequest reads the complete PUB request at the start of the held bytes, if present.
func (r *listenerRelay) heldRequest() (natsgo.Msg, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.heldBy == nil {
		return natsgo.Msg{}, false
	}
	header, rest, complete := bytes.Cut(r.heldBy.held, []byte("\r\n"))
	fields := strings.Fields(string(header))
	if !complete || len(fields) != 4 || fields[0] != "PUB" {
		return natsgo.Msg{}, false
	}
	size, err := strconv.Atoi(fields[3])
	if err != nil || size < 0 || size > len(rest)-2 || !bytes.HasPrefix(rest[size:], []byte("\r\n")) {
		return natsgo.Msg{}, false
	}
	return natsgo.Msg{Subject: fields[1], Reply: fields[2], Data: rest[:size]}, true
}

// release replays just the held request over the test's direct connection to the server.
// The server replies to the listener's original inbox, resubscribed on reconnect.
func (r *listenerRelay) release(t *testing.T, publisher *natsgo.Conn) {
	t.Helper()
	request, ok := r.heldRequest()
	if !ok {
		t.Fatal("relay did not capture a complete NATS PUB request with a reply inbox")
	}
	if err := publisher.PublishRequest(request.Subject, request.Reply, request.Data); err != nil {
		t.Fatalf("replay held request for %s: %v", request.Subject, err)
	}
	ctx, cancel := clock.WithShownDeadline(testwait.Context(t))
	defer cancel()
	if err := publisher.FlushWithContext(ctx); err != nil {
		t.Fatalf("flush the replay of the held request for %s: %v", request.Subject, err)
	}
}

// cut drops every live link as drop does and refuses every connection accepted after it, so the
// client's reconnect (MaxReconnect -1, internal/bus's options) never completes and the bus stays
// unreachable for the rest of the test. drop alone leaves the relay forwarding, which is what a
// reconnect through the same relay needs.
func (r *listenerRelay) cut() {
	r.severed.Store(true)
	r.drop()
}

// close stops accepting clients and cuts the remaining links.
func (r *listenerRelay) close() {
	_ = r.listener.Close()
	r.cut()
}

// During a deploy, the replacement reconnects while its durable lookup is held. Recovery
// must leave the bind in flight while the role lane forwards messages. After a recovery
// attempt leaves the bind alone, SIGTERM and the released lookup let startup shut down in order,
// with every later durable lookup kept from the server, so no recovery's bind of the durable the
// old task holds is refused before the drain stops the client.
//
// The listener holds its request wait (heldRequestWaitListenerBinary), as drain_test.go's lost
// lookup does, so no bind's lookup the row holds ends at the main client's 10 s JetStream wait
// however late a loaded runner reaches the next step: neither the startup bind's, which
// holdNextBind holds until the release, nor a recovery's, which the relay keeps from the server
// after the signal while the stop may spend up to stopHTTPGrace and stopLaneGrace (15 s) before
// the drain. A lookup that ended there would end its bind, and the next recovery attempt would
// bind the durable the old task holds, which the server refuses and the bus logs at ERROR. Its
// bucket reads keep their 10 s: held too, a watcher's stream read the server answered late stayed
// in flight into the drain, which logs that at ERROR (4 of 192 runs on a loaded machine).
func TestListenerReconnectWithBindInFlightShutsDownAfterForwardingRoles(t *testing.T) {
	t.Parallel()
	const (
		machineID = "reconnect-bind-sigterm"
		holderID  = "ses_reconnect_bind_sigterm_holder"
		role      = "reconnect-bind-sigterm-role"
		messages  = 2
	)
	uri := testnats.URL(t)
	relay := startListenerRelay(t, uri)
	old, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the old task: %v", err)
	}
	t.Cleanup(old.Close)
	consumer := "listener-" + machineID
	durable, err := startListenerSubscription(old, consumer, func(*natsgo.Msg) {})
	if err != nil {
		t.Fatalf("bind the durable as the old task: %v", err)
	}
	ctx := testwait.Context(t)
	testwait.Until(t, "the old task's durable to become push-bound", func() (string, bool) {
		info, err := old.JS().ConsumerInfo(bus.Stream, consumer, natsgo.Context(ctx))
		if err != nil {
			return err.Error(), false
		}
		return "consumer is not push-bound", info.PushBound
	})
	relay.watchDurable(consumer)
	listener := startListenerProcess(t, heldRequestWaitListenerBinary(t), relay.relayed, machineID)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's output:\n%s", listener.Output.String())
		}
	})
	listener.WaitForOutput(t, "subscribe failed, retrying")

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

	relay.holdNextBind(t)
	testwait.Receive(t, "the listener's durable bind to reach the controlled relay", relay.swallowed)
	// The trigger can arrive before the rest of the request on a split TCP read.
	testwait.Until(t, "the relay to capture the complete durable lookup", func() (string, bool) {
		_, ok := relay.heldRequest()
		return "incomplete NATS PUB request", ok
	})
	relay.drop()
	// The role lane holds a connection of its own (bus.ConnectRoleLane), which reconnects, and sends
	// its subscription again, beside the main client's. The main client is named
	// `envoy-listener <instance>` (connectListenerBus), which slog quotes for its space.
	listener.WaitForOutput(t, `envoy nats reconnected name="envoy-listener `, "envoy nats reconnected name=envoy-role-lane ")
	const leftToBind = "envoy nats resubscribe left to the bind in flight"
	output := testwait.Until(t, "the restore to report the bind in flight", func() (string, bool) {
		output := listener.Output.String()
		return output, strings.Contains(output, leftToBind) ||
			strings.Contains(output, "envoy nats resubscribe failed") ||
			strings.Contains(output, `envoy nats resubscribing name="envoy-listener `)
	})
	if !strings.Contains(output, " INFO "+leftToBind+` name="envoy-listener `) {
		t.Fatalf("the restore did not report the bind in flight at INFO:\n%s", output)
	}
	if line := firstErrorLine(output); line != "" {
		t.Fatalf("the reconnect with a bind in flight logged ERROR: %s", line)
	}
	if strings.Contains(output, "durable bound") {
		t.Fatalf("the durable bound before the role messages proved the reconnect window:\n%s", output)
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

	// Wait for a new recovery attempt to leave the bind in flight, as the reconnect's restore did.
	const recoveryAttempt = `envoy nats recovery attempt name="envoy-listener `
	attempts := strings.Count(listener.Output.String(), recoveryAttempt)
	testwait.Until(t, "the next main client recovery attempt to finish its restore", func() (string, bool) {
		out := listener.Output.String()
		if strings.Count(out, recoveryAttempt) <= attempts {
			return out, false
		}
		tail := out[strings.LastIndex(out, recoveryAttempt):]
		return out, strings.Contains(tail, leftToBind+` name="envoy-listener `) || firstErrorLine(out) != ""
	})
	// The released lookup ends the bind, and the main client's recovery keeps its attempts until the
	// shutdown's drain stops the client (bus.Client.Drain), seconds later on a loaded runner. An
	// attempt in that gap binds the durable itself; the old task holds it, so the server refuses the
	// bind and the bus logs that at ERROR (recoverUntilHealthy), as it does for every refused restore.
	// From here the relay keeps every durable lookup from the server, so such a bind is still in
	// flight when the drain closes the connection, after the stop, and the bus logs its end at INFO.
	// Such a bind waits for its lookup's answer as long as the listener's held request wait, which
	// outlasts the test binary, so it ends at the drain however long the stop takes: the row reads
	// the shutdown, not whether the shutdown beat the recovery's backoff or a request's wait.
	//
	// One ordering costs the row time and decides nothing: the startup bind loop waits 100 ms after
	// the released lookup's refusal (durableBindIntervalBuild) before it tries again, and a listener
	// that handles the signal later than that sends one more lookup, the start's check of the durable,
	// which the relay withholds too. That check ends at its own 10 s (durableNamesTimeout, which no
	// build moves), the loop then reads the signal and the start shuts down, and the recoveries'
	// binds are still in flight at the drain as above. Were that check held as long as a bind's
	// lookup, the listener would not exit, and the row would fail at its give-up, slowly and never
	// falsely.
	relay.withholdEach(durableLookup(consumer))
	listener.Terminate(t)
	relay.release(t, publisher)
	listener.WaitExit(t, "SIGTERM with the bind held until after the signal")
	t.Logf("the relay kept %d durable lookup(s) from the server after the signal", relay.withheldCount())
	output = listener.Output.String()
	for _, line := range []string{"received signal, shutting down", "envoy-listener shutdown complete"} {
		if !strings.Contains(output, line) {
			t.Fatalf("the listener did not log %q:\n%s", line, output)
		}
	}
	if line := firstErrorLine(output); line != "" {
		t.Fatalf("the ordered SIGTERM shutdown logged ERROR: %s", line)
	}
	// The relay keeps the durable lookup alone from the server. A hold of the drain's own traffic
	// would end the drain on a reconnecting connection, which the listener reports at WARN only.
	if strings.Contains(output, "nats drain error") {
		t.Fatalf("the ordered SIGTERM shutdown did not drain the main client:\n%s", output)
	}
	if !durable.IsValid() {
		t.Fatal("the old task's durable subscription was lost when the replacement stopped")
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
