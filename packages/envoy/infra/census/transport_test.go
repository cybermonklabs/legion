package census

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type recorder struct {
	mu   sync.Mutex
	seen []string
}

func (r *recorder) record(request *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen = append(r.seen, request.Method+" "+request.Host+request.URL.Path+" "+request.Header.Get("Authorization"))
}

func (r *recorder) requests() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.seen)
}

func (r *recorder) before(next http.Handler) http.Handler {
	return http.HandlerFunc(func(out http.ResponseWriter, request *http.Request) {
		r.record(request)
		next.ServeHTTP(out, request)
	})
}

func brokerTransport(t *testing.T, w *startWorld, trusted *httptest.Server, routes map[string]string) *http.Transport {
	t.Helper()
	transport := w.fixture.Client().Transport.(*http.Transport).Clone()
	pool := transport.TLSClientConfig.RootCAs.Clone()
	pool.AddCert(trusted.Certificate())
	transport.TLSClientConfig.RootCAs = pool
	var dialer net.Dialer
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if routed, ok := routes[address]; ok {
			address = routed
		}
		return dialer.DialContext(ctx, network, address)
	}
	t.Cleanup(transport.CloseIdleConnections)
	return transport
}

//nolint:paralleltest // Start's HTTP client uses http.DefaultTransport, which the test points at the fixture's network.
func TestStartRefusesAnUntrustedBrokerURLBeforeAnyMint(t *testing.T) {
	for _, row := range []struct {
		name    string
		url     func(tlsBroker, plainBroker string, port int) string
		trusted bool
	}{
		{"https", func(tlsBroker, _ string, _ int) string { return tlsBroker }, true},
		{"http to 127.0.0.1", func(_, plainBroker string, _ int) string { return plainBroker }, true},
		{"http to [::1]", func(_, _ string, port int) string { return fmt.Sprintf("http://[::1]:%d", port) }, true},
		{"http to broker.example", func(_, _ string, _ int) string { return "http://broker.example" }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := newStartWorld(t)
			w.fixture.SetClock(time.Now)
			w.fixture.SetHoldResponse(http.StatusServiceUnavailable, json.RawMessage(`{"error":"unavailable","message":"the broker answers no row"}`))
			broker := &recorder{}
			tlsBroker := httptest.NewTLSServer(broker.before(w.fixture))
			t.Cleanup(tlsBroker.Close)
			plainBroker := httptest.NewServer(broker.before(w.fixture))
			t.Cleanup(plainBroker.Close)
			listener := plainBroker.Listener.Addr().String()
			port := plainBroker.Listener.Addr().(*net.TCPAddr).Port
			transport := brokerTransport(t, w, tlsBroker, map[string]string{fmt.Sprintf("[::1]:%d", port): listener, "broker.example:80": listener})
			previous := http.DefaultTransport
			http.DefaultTransport = transport
			t.Cleanup(func() { http.DefaultTransport = previous })
			w.req.BrokerURL = row.url(tlsBroker.URL, plainBroker.URL, port)

			result, err := Start(t.Context(), w.req)
			require.NoError(t, err)
			if !row.trusted {
				require.Empty(t, broker.requests(), "a refused broker URL receives no token")
				require.Zero(t, w.fixture.Effects().Mints)
				require.Empty(t, w.fixture.Trace(), "a refused broker URL reaches no Kubernetes, STS or IAM endpoint")
				noReading(t, result, ReasonInvalidInput)
				return
			}
			noReading(t, result, ReasonHoldUnreadable)
			require.Contains(t, result.NoReading.Message, "HTTP 503")
			require.Equal(t, 1, w.fixture.Effects().Mints)
			require.Equal(t, 1, w.fixture.Effects().HoldReads, "the broker admits the token the census minted")
			requests := broker.requests()
			require.Len(t, requests, 1)
			require.True(t, strings.HasPrefix(requests[0], "GET "+strings.TrimPrefix(strings.TrimPrefix(w.req.BrokerURL, "https://"), "http://")+"/v1/nats-hold Bearer eyJ"), requests[0])
		})
	}
}

func TestCensusFollowsNoRedirect(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		location func(httpTarget, httpsBroker string) string
	}{
		{"same HTTPS host without redirect", nil},
		{"same HTTPS host 307", func(_, httpsBroker string) string { return httpsBroker + "/redirected-hold" }},
		{"to an http URL", func(httpTarget, _ string) string { return httpTarget + "/v1/nats-hold" }},
		{"to another host", func(_, _ string) string { return "https://other.example.com/v1/nats-hold" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newStartWorld(t)
			target := &recorder{}
			httpTarget := httptest.NewServer(target.before(w.fixture))
			t.Cleanup(httpTarget.Close)
			httpsTarget := httptest.NewTLSServer(target.before(w.fixture))
			t.Cleanup(httpsTarget.Close)
			var broker *httptest.Server
			broker = httptest.NewTLSServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/redirected-hold" {
					target.record(r)
					r = r.Clone(r.Context())
					r.URL.Path = "/v1/nats-hold"
				} else if row.location != nil && r.URL.Path == "/v1/nats-hold" {
					http.Redirect(out, r, row.location(httpTarget.URL, broker.URL), http.StatusTemporaryRedirect)
					return
				}
				w.fixture.ServeHTTP(out, r)
			}))
			t.Cleanup(broker.Close)
			w.req.BrokerURL = broker.URL
			w.deps.http = &http.Client{Transport: brokerTransport(t, w, broker, map[string]string{"other.example.com:443": httpsTarget.Listener.Addr().String()})}

			result := w.run(t)
			require.Empty(t, target.requests(), "the census sends nothing to a redirect's target")
			if row.location == nil {
				require.NotNil(t, result.Reading)
				require.Equal(t, 2, w.fixture.Effects().HoldReads)
				return
			}
			noReading(t, result, ReasonHoldUnreadable)
			require.Contains(t, result.NoReading.Message, "HTTP 307")
			require.Zero(t, w.fixture.Effects().HoldReads)
		})
	}
}
