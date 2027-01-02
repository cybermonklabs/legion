package main

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type subjectStallRelay struct {
	listener net.Listener
	target   string
	relayed  string

	swallowed testwait.Stream[string]

	mu       sync.Mutex
	prefixes []string
	conns    []net.Conn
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
	return slices.ContainsFunc(r.prefixes, func(prefix string) bool { return strings.HasPrefix(subject, prefix) })
}

func (r *subjectStallRelay) stall(prefixes ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prefixes = prefixes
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
	t.Parallel()
	relay := startSubjectStallRelay(t, testnats.URL(t))
	client, err := bus.ConnectOwningStream([]string{relay.relayed}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener's bus through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	bustest.Fixture(client.Conn)
	ci := openReadyCIStore(t, client)
	fake := clocktest.New(time.Unix(0, 0))
	handler := healthzOf(&listenerDeps{client: client, clock: fake, ciStore: ci, caches: listenerCaches(ci, nil)}, nil)
	wantHealthy(t, handler, "with JetStream answering")

	relay.stall("$JS.", "$KV.")
	arrived := fake.Now()
	answered := routeAnswer(t, handler, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	fake.AwaitArmed(t, "the /healthz budget", 1)
	testwait.Next(t, "the relay to swallow a read of the CI bucket", &relay.swallowed, func(subject string) bool {
		return subject == "$JS.API.STREAM.INFO.KV_"+bus.CIStateBucket
	})
	select {
	case early := <-answered:
		code, health := readHealth(t, early)
		t.Fatalf("/healthz with JetStream stalled answered %d %+v before its budget ended", code, health)
	default:
	}
	fake.Set(arrived.Add(healthzBudget))
	code, health := readHealth(t, testwait.Receive(t, "/healthz with JetStream stalled to answer at its budget", answered))
	if want := "CI KV unavailable: " + context.DeadlineExceeded.Error(); code != http.StatusServiceUnavailable || health.Status != listenerwire.HealthUnhealthy || health.Error != want {
		t.Fatalf("/healthz with JetStream stalled = %d %+v, want 503 unhealthy with the error %q", code, health, want)
	}
}
