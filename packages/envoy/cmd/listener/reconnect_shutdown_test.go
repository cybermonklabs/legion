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

type listenerRelay struct {
	listener net.Listener
	target   string
	relayed  string
	ctx      context.Context
	severed  atomic.Bool

	mu          sync.Mutex
	trigger     []byte
	holdAfter   int
	hook        func()
	hookTrigger []byte
	hookAfter   int
	links       []*listenerRelayLink
	heldBy      *listenerRelayLink

	swallowed chan struct{}
}

type listenerRelayLink struct {
	client, server net.Conn
	held           []byte
	seen           []byte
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
			if _, writeErr := server.Write(buffer[:n]); writeErr != nil {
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
	if r.heldBy == nil {
		r.heldBy = link
	}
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
	r.heldBy = nil
	for _, link := range r.links {
		link.seen = nil
	}
}

func (r *listenerRelay) watchDurable(consumer string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.trigger = []byte("PUB $JS.API.CONSUMER.INFO." + bus.Stream + "." + consumer + " ")
}

func (r *listenerRelay) holdNextBind(t *testing.T) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, link := range r.links {
		if seen := bytes.Count(link.seen, r.trigger); seen >= 3 {
			r.holdAfter = seen + 1 + seen%2
			return
		}
	}
	t.Fatal("relay did not see the startup lookup and the first durable bind's two lookups")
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

func (r *listenerRelay) cut() {
	r.severed.Store(true)
	r.drop()
}

func (r *listenerRelay) close() {
	_ = r.listener.Close()
	r.cut()
}

// During a deploy, the replacement reconnects while its durable lookup is held. Recovery
// must leave the bind in flight while the role lane forwards messages. After a recovery
// attempt leaves the bind alone, SIGTERM starts an ordered shutdown; the release answers the held
// lookup while the stop runs. Every later durable lookup is kept from the server, so no recovery's
// bind of the durable the old task holds is refused before the drain stops the client.
//
// The listener holds its request wait (heldRequestWaitListenerBinary), as drain_test.go's lost
// lookup does, so no bind's lookup the row holds ends at the main client's 10 s JetStream wait
// however late a loaded runner reaches the next step: neither the startup bind's, which
// holdNextBind holds until the release, nor a recovery's, which the proxy keeps from the server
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
	proxy := testnats.StartProxy(t, uri)
	relay := startListenerRelay(t, proxy.URL())
	old, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the old task: %v", err)
	}
	t.Cleanup(old.Close)
	consumer := "listener-" + machineID
	durable, err := startListenerSubscription(t.Context(), old, consumer, func(*natsgo.Msg) {})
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
	testwait.Until(t, "the relay to capture the complete durable lookup", func() (string, bool) {
		_, ok := relay.heldRequest()
		return "incomplete NATS PUB request", ok
	})
	relay.drop()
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
	proxy.Withhold("$JS.API.CONSUMER.INFO."+bus.Stream+"."+consumer, "")
	listener.Terminate(t)
	relay.release(t, publisher)
	listener.WaitExit(t, "SIGTERM with the bind held until after the signal")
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
		t.Fatal("the old task's durable subscription was lost when the replacement stopped")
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
