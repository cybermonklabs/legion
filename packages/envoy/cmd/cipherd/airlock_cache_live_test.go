// cmd/cipherd/airlock_cache_live_test.go
// A row against the REAL compiled broker: the real values its airlock's proxy read for a grant's
// call leave that process's value cache once the grant is revoked, and the 407 of the next call on
// the same proxy connection says how many entries that call's read took out
// (Cipher-Proxy-Values-Removed). The row reads the process's own metrics port for
// broker_airlock_value_entries, and holds that count to what the gauge lost.
package main

import (
	"bufio"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/placeholder"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// valuesRemovedHeader is the count of value cache entries the 407 of a request whose read found
// its grant ended took out (proxy's valuesRemovedHeader).
const valuesRemovedHeader = "Cipher-Proxy-Values-Removed"

// cacheTokenValue is the stand-in value of the AIRLOCK_TOKEN secret the reread rig stores
// (airlock_reread_test.go, writeSecrets): the real value the proxy puts in place of the
// grant's placeholder.
const cacheTokenValue = "the-real-airlock-token"

// TestTheBinaryEvictsAnEndedGrantsValues: the compiled broker's proxy carries a real call of a
// grant to a stand-in service, which puts the grant's values in its cache: the gauge reads 1. The
// pod revokes the grant through the broker's own route, and the next call, on the same proxy
// connection, is refused 407 GRANT_NOT_LIVE with Cipher-Proxy-Values-Removed: 1, and the gauge
// has lost exactly that one entry. The call after it is refused with no such header, and so is a
// CONNECT whose password no grant holds; the gauge stands at 0, and the service was sent the first
// call alone.
func TestTheBinaryEvictsAnEndedGrantsValues(t *testing.T) {
	t.Parallel()
	const boundHost = "cache.airlock.test"
	upstream, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Hosts: []string{boundHost}})
	if err != nil {
		t.Fatalf("start the stand-in service: %v", err)
	}
	t.Cleanup(upstream.Close)
	r := startAirlockRereadWith(t, airlockRereadExtras{upstream: upstream}, []string{boundHost})
	metricsAddr := r.broker.MetricsAddr(t)
	entries := func() float64 {
		t.Helper()
		return scrapeMetric(t, metricsAddr, "broker_airlock_value_entries")[""]
	}
	token := r.grant("AIRLOCK_TOKEN")

	answer, body, _ := cacheCall(t, token, boundHost, "/v1/first")
	if answer.StatusCode != http.StatusOK || answer.Header.Get("Cipher-Proxy-Forwarded") != "true" {
		t.Fatalf("the first call through the proxy = %d, Cipher-Proxy-Forwarded %q (%s); want the service's 200", answer.StatusCode, answer.Header.Get("Cipher-Proxy-Forwarded"), body)
	}
	if seen := upstream.Requests(); len(seen) != 1 || seen[0].Header.Get("Authorization") != "Bearer "+cacheTokenValue {
		t.Fatalf("the service was sent %d requests, the first with Authorization %q; want the one call, carrying the real token", len(seen), authorizationOf(seen))
	}
	before := entries()
	if before != 1 {
		t.Fatalf("broker_airlock_value_entries = %v after the grant's first call; want 1", before)
	}

	if status, revoked := r.api.signed(r.pod, "/v1/grants/"+token.grantID+"/revoke", nil); status != http.StatusOK {
		t.Fatalf("the pod's revoke of grant %s = %d %s; want 200", token.grantID, status, revoked)
	}
	answer, body, reused := cacheCall(t, token, boundHost, "/v1/second")
	if !reused {
		t.Fatal("the call after the revoke opened a new proxy connection; want it on the one the first call used")
	}
	if got := answer.Header.Values(valuesRemovedHeader); answer.StatusCode != http.StatusProxyAuthRequired || answer.Header.Get("Cipher-Proxy-Code") != "GRANT_NOT_LIVE" ||
		answer.Header.Get("Cipher-Proxy-Forwarded") != "false" || !slices.Equal(got, []string{"1"}) {
		t.Fatalf("the call after the revoke = %d, Cipher-Proxy-Code %q, Cipher-Proxy-Forwarded %q, %s %q (%s); want the proxy's own 407 GRANT_NOT_LIVE saying it took 1 entry out",
			answer.StatusCode, answer.Header.Get("Cipher-Proxy-Code"), answer.Header.Get("Cipher-Proxy-Forwarded"), valuesRemovedHeader, got, body)
	}
	if after := entries(); before-after != 1 {
		t.Fatalf("broker_airlock_value_entries went from %v to %v over the 407 that said it took 1 entry out; want exactly 1 less", before, after)
	}

	answer, body, _ = cacheCall(t, token, boundHost, "/v1/third")
	if answer.StatusCode != http.StatusProxyAuthRequired || answer.Header.Values(valuesRemovedHeader) != nil {
		t.Fatalf("the second call after the revoke = %d, %s %q (%s); want 407 and none: the entry was taken out once", answer.StatusCode, valuesRemovedHeader, answer.Header.Values(valuesRemovedHeader), body)
	}
	unknown := refusedConnect(t, r.proxyAddr, boundHost, placeholder.Prefix+"unknownunknownunknownunknown0001")
	if unknown.StatusCode != http.StatusProxyAuthRequired || unknown.Header.Values(valuesRemovedHeader) != nil {
		t.Fatalf("a CONNECT whose password no grant holds = %d, %s %q; want 407 and none", unknown.StatusCode, valuesRemovedHeader, unknown.Header.Values(valuesRemovedHeader))
	}
	if after := entries(); after != 0 {
		t.Fatalf("broker_airlock_value_entries = %v after the refusals; want 0", after)
	}
	if seen := upstream.Requests(); len(seen) != 1 {
		t.Fatalf("the service was sent %d requests; want the first call alone", len(seen))
	}
}

// cacheCall sends GET https://host/path through the proxy on g's client, carrying g's placeholder
// in Authorization: its answer, its body, and whether the client sent it on a proxy connection it
// already held.
func cacheCall(t *testing.T, g proxied, host, path string) (*http.Response, string, bool) {
	t.Helper()
	var reused atomic.Bool
	trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { reused.Store(info.Reused) }}
	request, err := http.NewRequestWithContext(httptrace.WithClientTrace(t.Context(), trace), http.MethodGet, "https://"+host+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+g.placeholder)
	answer, err := g.client.Do(request)
	if err != nil {
		t.Fatalf("GET %s through the airlock's proxy: %v", path, err)
	}
	defer answer.Body.Close()
	body, err := io.ReadAll(answer.Body)
	if err != nil {
		t.Fatalf("read the answer to GET %s: %v", path, err)
	}
	return answer, string(body), reused.Load()
}

// refusedConnect writes one CONNECT of host on a connection of its own to the proxy at proxyAddr,
// with password as its proxy password, and answers what came back with its body read.
func refusedConnect(t *testing.T, proxyAddr, host, password string) *http.Response {
	t.Helper()
	conn, err := net.Dial("tcp", proxyAddr)
	if err != nil {
		t.Fatalf("dial the proxy: %v", err)
	}
	defer conn.Close()
	if deadline, bounded := testwait.GiveUpAt(t); bounded {
		_ = conn.SetDeadline(deadline)
	}
	target := net.JoinHostPort(host, "443")
	credential := base64.StdEncoding.EncodeToString([]byte("agent:" + password))
	if _, err := io.WriteString(conn, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\nProxy-Authorization: Basic "+credential+"\r\n\r\n"); err != nil {
		t.Fatalf("write the CONNECT: %v", err)
	}
	answer, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatalf("read the answer to the CONNECT: %v", err)
	}
	defer answer.Body.Close()
	_, _ = io.Copy(io.Discard, answer.Body)
	return answer
}

// authorizationOf is the Authorization header of the first request seen, "" for none.
func authorizationOf(seen []proxyrulestest.Request) string {
	if len(seen) == 0 {
		return ""
	}
	return seen[0].Header.Get("Authorization")
}
