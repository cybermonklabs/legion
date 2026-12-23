package main

import (
	"bufio"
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

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// healthzWithin is a probe's own timeout that /healthz must answer a JetStream that stopped
// answering inside: its healthzBudget (3 s) and a margin, well inside the JetStream MaxWait (10 s).
const healthzWithin = 3500 * time.Millisecond

// subjectStallRelay forwards NATS client connections to a server. Once stall names subject
// prefixes, it drops each PUB or HPUB from the client whose subject starts with one, payload and
// all, and forwards every other line: the server never sees those requests, so they get no
// answer, while a core PING still gets its PONG. It is how JetStream alone stops answering.
// stallFirst drops only the first few such requests and forwards the rest, which is how one
// request is lost on a connection that stays up. swallowed holds the subject of each request it
// dropped, in the order the client sent them, and dropped holds the same requests with the reply
// subject each named, so a row can answer one as a server would.
type subjectStallRelay struct {
	listener net.Listener
	target   string
	relayed  string

	swallowed testwait.Stream[string]
	dropped   testwait.Stream[droppedRequest]

	mu       sync.Mutex
	prefixes []string
	conns    []net.Conn
	// limited is set by stallFirst, which drops only left more requests.
	limited bool
	left    int
}

// droppedRequest is a request subjectStallRelay dropped: its subject, and the reply subject its
// answer was to go to, "" for a publish that named none.
type droppedRequest struct {
	subject string
	reply   string
}

// replyOf is the reply subject the fields of a PUB or HPUB line name, "" when they name none.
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
			if r.stalls(fields[1]) {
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

func (r *subjectStallRelay) stalls(subject string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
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

// stall drops every request from here on whose subject starts with one of prefixes.
func (r *subjectStallRelay) stall(prefixes ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prefixes = prefixes
	r.limited = false
}

// stallFirst drops the next n requests whose subject starts with one of prefixes, and forwards
// every one after them.
func (r *subjectStallRelay) stallFirst(n int, prefixes ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prefixes = prefixes
	r.limited = true
	r.left = n
}

func (r *subjectStallRelay) close() {
	_ = r.listener.Close()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, conn := range r.conns {
		_ = conn.Close()
	}
}

// /healthz flushes the connection first, a core PING, and then pings each cache's bucket and reads
// the durable consumer's info, which are JetStream requests. nats.go's KV Status takes no context
// and the info read waited out the JetStream MaxWait (10 s), so a JetStream that stops answering
// while core NATS still does held /healthz past a probe's own timeout, and the container health
// check (`curl -sf`) failed. Each must answer inside /healthz's 3 s budget instead, and still fail
// that check: 503 unhealthy, naming the dependency and the context's deadline. The negative control
// is /healthz on the same rig before the stall: 200 healthy.
//
// The budget is armed on the listener's clock, a fake here: the request starts, the budget is
// armed, the relay swallows the request the stall holds, and /healthz has not answered; the fake
// then moves to the request's arrival plus healthzBudget, and the 503 must come there. A budget
// armed past that moment is still pending after the move, which fails the row naming the 503 that
// did not come.
func TestHealthzAnswersAJetStreamThatStoppedAnsweringInsideItsBudget(t *testing.T) {
	// Not parallel: its test lease (testLeaseTiming) lapses if one renewal is 300 ms late.
	if healthzBudget >= healthzWithin {
		t.Fatalf("healthzBudget is %s, want it inside a probe's own timeout of %s", healthzBudget, healthzWithin)
	}
	for _, stall := range []struct {
		name      string
		machineID string
		prefixes  []string
		// request is the subject prefix of the request /healthz makes that the stall holds.
		request string
		want    string
	}{
		{"every JetStream request", "box-stall-all", []string{"$JS.", "$KV."}, "$JS.API.STREAM.INFO.", "interest KV unavailable: context deadline exceeded"},
		{"the durable consumer's info read", "box-stall-info", []string{"$JS.API.CONSUMER.INFO."}, "$JS.API.CONSUMER.INFO.", "durable consumer unavailable: context deadline exceeded"},
	} {
		t.Run(stall.name, func(t *testing.T) {
			relay := startSubjectStallRelay(t, testnats.URL(t))
			// The pod receiving the durable, through the relay: its bus client, its lease's bucket
			// connection and its receive loop, which binds the durable as the lease holder.
			rig := startReceiverRig(t, relay.relayed, stall.machineID, "pod-a", func(_ context.Context, msg *natsgo.Msg) { _ = msg.Ack() }, testReceiveTiming(), testLeaseTiming())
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
