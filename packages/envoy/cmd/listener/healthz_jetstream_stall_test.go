package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

const healthzWithin = 3500 * time.Millisecond

type subjectStallRelay struct {
	listener net.Listener
	target   string
	relayed  string

	swallowed testwait.Stream[string]
	dropped   testwait.Stream[droppedRequest]

	mu       sync.Mutex
	prefixes []string
	conns    []net.Conn
	limited  bool
	left     int
	passes   string
}

type droppedRequest struct {
	subject string
	reply   string
}

func replyOf(fields []string) string {
	if (strings.EqualFold(fields[0], "PUB") && len(fields) == 4) || (strings.EqualFold(fields[0], "HPUB") && len(fields) == 5) {
		return fields[2]
	}
	return ""
}

func startSubjectStallRelay(t *testing.T, uri string) *subjectStallRelay {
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
	relay := &subjectStallRelay{listener: listener, target: server.Host, relayed: relayed.String()}
	t.Cleanup(relay.close)
	go relay.serve()
	return relay
}

func (r *subjectStallRelay) serve() {
	for {
		client, err := r.listener.Accept()
		if err != nil {
			return
		}
		go r.relay(client)
	}
}

func (r *subjectStallRelay) relay(client net.Conn) {
	server, err := net.Dial("tcp", r.target)
	if err != nil {
		_ = client.Close()
		return
	}
	r.mu.Lock()
	r.conns = append(r.conns, client, server)
	r.mu.Unlock()
	defer func() { _ = server.Close() }()
	go func() {
		_, _ = io.Copy(client, server)
		_ = client.Close()
	}()
	lines := bufio.NewReader(client)
	for {
		line, err := lines.ReadBytes('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(string(line))
		var payload []byte
		if len(fields) >= 3 && (strings.EqualFold(fields[0], "PUB") || strings.EqualFold(fields[0], "HPUB")) {
			size, err := strconv.Atoi(fields[len(fields)-1])
			if err != nil {
				return
			}
			payload = make([]byte, size+len("\r\n"))
			if _, err := io.ReadFull(lines, payload); err != nil {
				return
			}
			if r.stalls(fields[1], payload) {
				r.swallowed.Add(fields[1])
				r.dropped.Add(droppedRequest{subject: fields[1], reply: replyOf(fields)})
				continue
			}
		}
		if _, err := server.Write(append(line, payload...)); err != nil {
			return
		}
	}
}

func (r *subjectStallRelay) stalls(subject string, payload []byte) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.passes != "" && bytes.Contains(payload, []byte(r.passes)) {
		return false
	}
	if !slices.ContainsFunc(r.prefixes, func(prefix string) bool { return strings.HasPrefix(subject, prefix) }) {
		return false
	}
	if r.limited {
		if r.left == 0 {
			return false
		}
		r.left--
	}
	return true
}

func (r *subjectStallRelay) stall(prefixes ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prefixes = prefixes
	r.limited = false
}

func (r *subjectStallRelay) stallFirst(n int, prefixes ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prefixes = prefixes
	r.limited = true
	r.left = n
}

func (r *subjectStallRelay) pass(text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.passes = text
}

func (r *subjectStallRelay) close() {
	_ = r.listener.Close()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, conn := range r.conns {
		_ = conn.Close()
	}
}

func TestHealthzAnswersAJetStreamThatStoppedAnsweringInsideItsBudget(t *testing.T) {
	if healthzBudget >= healthzWithin {
		t.Fatalf("healthzBudget is %s, want it inside a probe's own timeout of %s", healthzBudget, healthzWithin)
	}
	for _, stall := range []struct {
		name      string
		machineID string
		prefixes  []string
		request   string
		want      string
	}{
		{"every JetStream request", "box-stall-all", []string{"$JS.", "$KV."}, "$JS.API.STREAM.INFO.", "interest KV unavailable: context deadline exceeded"},
		{"the durable consumer's info read", "box-stall-info", []string{"$JS.API.CONSUMER.INFO."}, "$JS.API.CONSUMER.INFO.", "durable consumer unavailable: context deadline exceeded"},
	} {
		t.Run(stall.name, func(t *testing.T) {
			relay := startSubjectStallRelay(t, testnats.URL(t))
			rig := startReceiverRigOnHeldLeaseClock(t, relay.relayed, stall.machineID, "pod-a", func(_ context.Context, msg *natsgo.Msg) { _ = msg.Ack() }, testReceiveTiming(), productionLeaseConfig())
			rig.awaitState(t, receiveActive, 10*time.Second)
			client := rig.client
			bustest.Fixture(client.Conn)
			ctx := testwait.Context(t)
			registry, err := store.Open(ctx, client.Conn, store.WithReplicas(1))
			if err != nil {
				t.Fatalf("open the interest registry: %v", err)
			}
			t.Cleanup(registry.StopWatch)
			sessions, err := session.OpenSessionRegistry(ctx, client.Conn, session.WithSessionReplicas(1))
			if err != nil {
				t.Fatalf("open the session registry: %v", err)
			}
			t.Cleanup(sessions.StopWatch)
			if err := registry.WaitForCacheReady(ctx); err != nil {
				t.Fatalf("wait for the interest cache: %v", err)
			}
			if err := sessions.WaitForCacheReady(ctx); err != nil {
				t.Fatalf("wait for the session cache: %v", err)
			}
			subscribeRoleLane(t, client)
			fake := clocktest.New(time.Unix(0, 0))
			var state atomic.Pointer[listenerDeps]
			state.Store(&listenerDeps{client: client, roleLane: client, registry: registry, sessions: sessions, caches: listenerCaches(registry, sessions, nil, nil), receiver: rig.receiver, clock: fake})
			handler := healthzHandler(&state, nil, nil, nil)
			serve := func() <-chan *httptest.ResponseRecorder {
				return routeAnswer(t, handler, httptest.NewRequest(http.MethodGet, "/healthz", nil))
			}
			read := func(recorder *httptest.ResponseRecorder) (int, map[string]any) {
				var body map[string]any
				_ = json.Unmarshal(recorder.Body.Bytes(), &body)
				return recorder.Code, body
			}
			if code, body := read(testwait.Receive(t, "/healthz with JetStream answering", serve())); code != http.StatusOK || body["status"] != "healthy" {
				t.Fatalf("/healthz with JetStream answering = %d %v, want 200 healthy", code, body)
			}

			relay.stall(stall.prefixes...)
			arrived := fake.Now()
			answered := serve()
			armed := fake.AwaitArmed(t, "the /healthz budget", 1)
			testwait.Next(t, "the relay to swallow /healthz's "+stall.request+" request", &relay.swallowed, func(subject string) bool {
				return strings.HasPrefix(subject, stall.request)
			})
			select {
			case early := <-answered:
				code, body := read(early)
				t.Fatalf("/healthz with %s stalled answered %d %v with its budget armed at %v and the fake not moved, want no answer before the budget ends", stall.name, code, body, armed)
			default:
			}
			budgetEnd := arrived.Add(healthzBudget)
			fake.Set(budgetEnd)
			if pending := fake.Armed(); len(pending) > 0 {
				t.Fatalf("/healthz with %s stalled gave no 503 at its budget, %s past its arrival (%s): its deadline is still armed at %v - a JetStream that stopped answering must be reported inside the budget",
					stall.name, healthzBudget, budgetEnd, pending)
			}
			code, body := read(testwait.Receive(t, "/healthz with "+stall.name+" stalled to answer at its budget", answered))
			if code != http.StatusServiceUnavailable || body["status"] != "unhealthy" || body["error"] != stall.want {
				t.Fatalf("/healthz with %s stalled = %d %v, want 503 unhealthy with the error %q", stall.name, code, body, stall.want)
			}
			t.Logf("/healthz with %s stalled: %d at its budget: %v", stall.name, code, body["error"])
		})
	}
}
