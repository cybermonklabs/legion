package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// discoveryFailedLine is the line the listener logs for an issuer whose discovery failed, at most
// once a minute for each issuer however often it tries again (oidc.LazyVerifier.Run).
const discoveryFailedLine = "oidc: discover the issuer; retrying in the background"

// The listener reads neither issuer's discovery document at its start: started while the cluster's
// issuer and Google's both cannot be read, it serves /healthz, and a caller on the shared token, at
// once. A projected token and a Google identity token are each answered 503 with Retry-After, never
// 401, while their issuer cannot be read, since the listener could not check them. Once the
// cluster's issuer answers again, the projected token is admitted, with no restart, at the
// listener's next discovery of it. envoy_listener_oidc_issuer_discovered reads 0 for both issuers
// while neither can be read, and then 1 for the cluster's and still 0 for Google's, and /healthz's
// "oidc" and "google" fields read false and false, then true and false. Each issuer's failed
// discovery is logged once a minute at most, though the listener's background loop tries it again
// round after round. Google's issuer is the real accounts.google.com, which the listener's own
// HTTPS_PROXY, a proxy of the test's that refuses every CONNECT, makes unreachable here and counts
// each attempt at; the cluster's stand-in is on loopback, which no proxy takes, and counts its own.
// The listener is a test build that tries a failed issuer again within milliseconds
// (promptListenerBinary), and the test waits for each attempt it reads, never for a span.
func TestTheListenerServesWhileItsIssuersCannotBeDiscovered(t *testing.T) {
	t.Parallel()
	cluster := oidctest.New(t)
	key := cluster.PublishKey(t, "listener-discovery-key")
	cluster.FailDiscovery(http.StatusServiceUnavailable)
	projected := cluster.Mint(t, key, cluster.Claims(listenerListedSubject, listenerTestAudience))
	googleClaims := cluster.Claims(listenerGoogleAccount, listenerGoogleAudience)
	googleClaims["iss"] = oidc.GoogleIssuer
	google := cluster.Mint(t, key, googleClaims)
	proxy, googleAttempts := refusingProxy(t)

	binary, uri := promptListenerBinary(t), testnats.URL(t)
	listener := startListenerProcess(t, binary, uri, "oidc-discovery-down",
		"ENVOY_OIDC_ISSUER="+cluster.URL(), "ENVOY_OIDC_AUDIENCE="+listenerTestAudience, "ENVOY_OIDC_ACCOUNTS="+listenerListedSubject,
		"ENVOY_OIDC_GOOGLE_AUDIENCE="+listenerGoogleAudience, "ENVOY_OIDC_GOOGLE_ACCOUNTS="+listenerGoogleAccount,
		"HTTPS_PROXY="+proxy)
	listener.waitHealthy(t)
	// Until a token reaches the listener, its background loop alone reads either issuer, one
	// attempt a round. A third attempt at each says the loop has retried; output capture is
	// waited for separately before reading its log stamps below.
	awaitReads(t, "the listener's third discovery attempt at the cluster's issuer", cluster.DiscoveryRequests, 3)
	awaitReads(t, "the listener's third discovery attempt at Google's issuer, through its proxy", googleAttempts, 3)
	base := "http://127.0.0.1:" + strconv.Itoa(listener.port)
	// ctx is every request's here: a call the listener never answers ends where the waits give up.
	ctx := testwait.Context(t)
	call := func(bearer string) *http.Response {
		t.Helper()
		request := mustRequest(t, http.MethodGet, base+"/v1/sessions").WithContext(ctx)
		request.Header.Set("Authorization", "Bearer "+bearer)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatalf("GET /v1/sessions: %v", err)
		}
		_ = response.Body.Close()
		return response
	}

	if response := call(listenerTestToken); response.StatusCode != http.StatusOK {
		t.Fatalf("the shared token while neither issuer can be read: status %d, want 200\n%s", response.StatusCode, listener.Output.String())
	}
	for name, token := range map[string]string{"a projected token": projected, "a Google identity token": google} {
		if response := call(token); response.StatusCode != http.StatusServiceUnavailable || response.Header.Get("Retry-After") == "" {
			t.Fatalf("%s while its issuer cannot be read: status %d, Retry-After %q; want 503 with Retry-After, never 401\n%s",
				name, response.StatusCode, response.Header.Get("Retry-After"), listener.Output.String())
		}
	}
	wantIssuerGauge(t, ctx, base, map[string]int{issuerCluster: 0, issuerGoogle: 0})
	wantIssuerHealth(t, ctx, base, false, false)

	cluster.FailDiscovery(0)
	testwait.Until(t, "a projected token admitted at the listener's next discovery of its issuer, with no restart", func() (string, bool) {
		status := call(projected).StatusCode
		if status != http.StatusOK && status != http.StatusServiceUnavailable {
			t.Fatalf("a projected token once its issuer answers: status %d, want 503 until the listener's next discovery and 200 from then on\n%s", status, listener.Output.String())
		}
		return "status " + strconv.Itoa(status), status == http.StatusOK
	})
	if response := call(google); response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("a Google identity token while Google's issuer still cannot be read: status %d, want 503", response.StatusCode)
	}
	wantIssuerGauge(t, ctx, base, map[string]int{issuerCluster: 1, issuerGoogle: 0})
	wantIssuerHealth(t, ctx, base, true, false)

	// Google's issuer never answers here, so its failure is logged again each minute the listener
	// runs; a listener that logged every failed round would write several lines within seconds.
	// The listener's own stamps say when it wrote each line (the log package's, which keep whole
	// seconds), so two lines of one issuer are at least a minute apart less that second.
	for _, issuer := range []string{cluster.URL(), oidc.GoogleIssuer} {
		testwait.Until(t, "the captured failed-discovery line for "+issuer, func() (string, bool) {
			output := listener.Output.String()
			select {
			case <-listener.Exited:
				output = listener.Output.String()
				if len(lineStamps(t, output, discoveryFailedLine, "issuer="+issuer)) == 0 {
					t.Fatalf("the listener logged no failed discovery of %s:\n%s", issuer, output)
				}
			default:
			}
			return output, len(lineStamps(t, output, discoveryFailedLine, "issuer="+issuer)) > 0
		})
	}
	output := listener.Output.String()
	for _, issuer := range []string{cluster.URL(), oidc.GoogleIssuer} {
		stamps := lineStamps(t, output, discoveryFailedLine, "issuer="+issuer)
		if len(stamps) == 0 {
			t.Fatalf("the listener logged no failed discovery of %s:\n%s", issuer, output)
		}
		for i := 1; i < len(stamps); i++ {
			if gap := stamps[i].Sub(stamps[i-1]); gap < time.Minute-time.Second {
				t.Fatalf("the listener logged failed discoveries of %s %s apart by its own stamps, %v, want at most one a minute:\n%s", issuer, gap, stamps, output)
			}
		}
	}
}

// wantIssuerHealth fails t unless the listener at base's /healthz answers "oidc" and "google" as
// the booleans named. The request carries ctx, the caller's testwait.Context.
func wantIssuerHealth(t *testing.T, ctx context.Context, base string, oidcRead, googleRead bool) {
	t.Helper()
	_, answered := do(t, mustRequest(t, http.MethodGet, base+"/healthz").WithContext(ctx))
	var body map[string]any
	if err := json.Unmarshal([]byte(answered), &body); err != nil {
		t.Fatalf("/healthz answered %q: %v", answered, err)
	}
	if body["oidc"] != oidcRead || body["google"] != googleRead {
		t.Fatalf("/healthz answers oidc %v and google %v, want %t and %t: %s", body["oidc"], body["google"], oidcRead, googleRead, answered)
	}
}

// wantIssuerGauge fails t unless the listener at base's /metrics carries
// envoy_listener_oidc_issuer_discovered with exactly the value want names for each issuer. The
// request carries ctx, the caller's testwait.Context.
func wantIssuerGauge(t *testing.T, ctx context.Context, base string, want map[string]int) {
	t.Helper()
	_, scraped := do(t, mustRequest(t, http.MethodGet, base+"/metrics").WithContext(ctx))
	for issuer, value := range want {
		line := `envoy_listener_oidc_issuer_discovered{issuer="` + issuer + `"} ` + strconv.Itoa(value)
		if !strings.Contains(scraped, line+"\n") {
			t.Fatalf("/metrics does not carry %s:\n%s", line, scraped)
		}
	}
}

// logLineStamp is the layout of the date and time the log package's lines begin with, slog's
// default handler's among them, in the machine's own zone: whole seconds, the package's standard
// flags, which the listener keeps.
const logLineStamp = "2006/01/02 15:04:05"

// lineStamps is the stamp of each of output's lines that carries every one of words, in order. It
// fails the test for such a line that does not begin with a stamp.
func lineStamps(t *testing.T, output string, words ...string) []time.Time {
	t.Helper()
	var stamps []time.Time
	for line := range strings.SplitSeq(output, "\n") {
		holds := true
		for _, word := range words {
			holds = holds && strings.Contains(line, word)
		}
		if !holds {
			continue
		}
		if len(line) < len(logLineStamp) {
			t.Fatalf("the line %q carries no stamp", line)
		}
		stamp, err := time.ParseInLocation(logLineStamp, line[:len(logLineStamp)], time.Local)
		if err != nil {
			t.Fatalf("read the stamp of the line %q: %v", line, err)
		}
		stamps = append(stamps, stamp)
	}
	return stamps
}

// refusingProxy is the URL of an HTTP proxy that answers every request it is sent, a CONNECT
// among them, 403 and closes the connection, held open until the test ends, and a count of the
// connections it has accepted. A process given it as HTTPS_PROXY reads no https issuer, Google's
// among them, and each attempt it makes at one is one connection here: Go's transport makes no
// second try of a proxy that refused its CONNECT on a fresh connection.
func refusingProxy(t *testing.T) (string, func() int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, conn)
			mu.Unlock()
			go func() {
				defer conn.Close()
				if _, err := http.ReadRequest(bufio.NewReader(conn)); err != nil {
					return
				}
				_, _ = io.WriteString(conn, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
			}()
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range conns {
			_ = conn.Close()
		}
	})
	return "http://" + ln.Addr().String(), func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(conns)
	}
}
