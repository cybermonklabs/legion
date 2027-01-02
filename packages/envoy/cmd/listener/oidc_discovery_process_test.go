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

	"github.com/sjawhar/envoy/internal/listener/callerstest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const discoveryFailedLine = "oidc: discover the issuer; retrying in the background"

func TestTheListenerServesWhileItsIssuersCannotBeDiscovered(t *testing.T) {
	t.Parallel()
	cluster := oidctest.New(t)
	key := cluster.PublishKey(t, "listener-discovery-key")
	cluster.FailDiscovery(http.StatusServiceUnavailable)
	projected := cluster.Mint(t, key, cluster.Claims(callerstest.ListedSubject, callerstest.Audience))
	googleClaims := cluster.Claims(callerstest.GoogleAccount, callerstest.GoogleAudience)
	googleClaims["iss"] = oidc.GoogleIssuer
	google := cluster.Mint(t, key, googleClaims)
	proxy, googleAttempts := refusingProxy(t)

	binary, uri := promptListenerBinary(t), testnats.URL(t)
	listener := startListenerProcess(t, binary, uri, "oidc-discovery-down",
		"ENVOY_OIDC_ISSUER="+cluster.URL(), "ENVOY_OIDC_AUDIENCE="+callerstest.Audience, "ENVOY_OIDC_ACCOUNTS="+callerstest.ListedSubject,
		"ENVOY_OIDC_GOOGLE_AUDIENCE="+callerstest.GoogleAudience, "ENVOY_OIDC_GOOGLE_ACCOUNTS="+callerstest.GoogleAccount,
		"HTTPS_PROXY="+proxy)
	listener.waitHealthy(t)
	awaitReads(t, "the listener's third discovery attempt at the cluster's issuer", cluster.DiscoveryRequests, 3)
	awaitReads(t, "the listener's third discovery attempt at Google's issuer, through its proxy", googleAttempts, 3)
	base := "http://127.0.0.1:" + strconv.Itoa(listener.port)
	ctx := testwait.Context(t)
	call := func(bearer string) *http.Response {
		t.Helper()
		request := mustRequest(t, http.MethodGet, base+signedInRead).WithContext(ctx)
		request.Header.Set("Authorization", "Bearer "+bearer)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatalf("GET /v1/sessions: %v", err)
		}
		_ = response.Body.Close()
		return response
	}

	if response := call(listenerTestToken); response.StatusCode != signedInStatus {
		t.Fatalf("the shared token while neither issuer can be read: status %d, want %d\n%s", response.StatusCode, signedInStatus, listener.Output.String())
	}
	for name, token := range map[string]string{"a projected token": projected, "a Google identity token": google} {
		if response := call(token); response.StatusCode != http.StatusServiceUnavailable || response.Header.Get("Retry-After") == "" {
			t.Fatalf("%s while its issuer cannot be read: status %d, Retry-After %q; want 503 with Retry-After, never 401\n%s",
				name, response.StatusCode, response.Header.Get("Retry-After"), listener.Output.String())
		}
	}
	wantIssuerGauge(t, ctx, base, map[string]int{"cluster": 0, "google": 0})
	wantIssuerHealth(t, ctx, base, false, false)

	cluster.FailDiscovery(0)
	testwait.Until(t, "a projected token admitted at the listener's next discovery of its issuer, with no restart", func() (string, bool) {
		status := call(projected).StatusCode
		if status != signedInStatus && status != http.StatusServiceUnavailable {
			t.Fatalf("a projected token once its issuer answers: status %d, want 503 until the listener's next discovery and %d from then on\n%s", status, signedInStatus, listener.Output.String())
		}
		return "status " + strconv.Itoa(status), status == signedInStatus
	})
	if response := call(google); response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("a Google identity token while Google's issuer still cannot be read: status %d, want 503", response.StatusCode)
	}
	wantIssuerGauge(t, ctx, base, map[string]int{"cluster": 1, "google": 0})
	wantIssuerHealth(t, ctx, base, true, false)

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

const logLineStamp = "2006/01/02 15:04:05"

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
