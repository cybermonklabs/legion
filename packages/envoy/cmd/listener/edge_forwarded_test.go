package main

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	edgeLBProject = "PRIV"
	edgeLBAddress = "34.120.0.1"
	edgeLBToken   = "access-token-of-the-collaborator"
)

func forwardedFor(address string) string { return address + ", " + edgeLBAddress }

type edgeLBPresentation struct {
	method, path, body   string
	authorization, proof string
}

func presentEdgeLB(t *testing.T, caller *ciphertokentest.Caller, method, path, token, body string) edgeLBPresentation {
	t.Helper()
	signed := caller.Signed(t, method, listenerBrokerOrigin+path, token)
	return edgeLBPresentation{method: method, path: path, body: body,
		authorization: signed.Header.Get("Authorization"), proof: signed.Header.Get("DPoP")}
}

func (p edgeLBPresentation) through(peer string, forwarded ...string) *http.Request {
	request := httptest.NewRequest(p.method, p.path, strings.NewReader(p.body))
	request.Host = "127.0.0.1:9020"
	request.RemoteAddr = peer
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", p.authorization)
	request.Header.Set("DPoP", p.proof)
	for _, line := range forwarded {
		request.Header.Add("X-Forwarded-For", line)
	}
	return request
}

func edgeLBBroker(t *testing.T, caller *ciphertokentest.Caller) *ciphertokentest.StubBroker {
	t.Helper()
	broker := ciphertokentest.NewStubBroker(t)
	answer := sessionAnswer("ses_collaborator", "outside@example.com", caller.JKT())
	answer.Projects = []string{edgeLBProject}
	broker.Says(edgeLBToken, answer)
	return broker
}

var noContent = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })

var trustedProxyRange = netip.MustParsePrefix("10.129.0.0/23")

func TestATrustedProxyServesABrokerTokenAlone(t *testing.T) {
	t.Parallel()
	const shared = "shared-envoy-bearer"
	caller := ciphertokentest.NewCaller(t)
	broker := edgeLBBroker(t, caller)
	met := metrics.New()
	refusals := newProxyRefusals(met)
	logs := &logtest.Buffer{}
	auth := func(token string) http.Handler {
		return apiAuth(listenerAPIAuth{token: token, brokers: listenerBrokerTokens(t, broker), trustedProxies: []netip.Prefix{trustedProxyRange},
			proxyRefusals: refusals, route: func(r *http.Request) string { return r.URL.Path },
			logger: logging.NewWithWriter("test-machine", logs)}, noContent)
	}
	open, bearer := auth(""), auth(shared)
	const proxy, direct = "10.129.0.7:40001", "192.0.2.10:40002"
	plain := func(peer, path, authorization string) *http.Request {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Host = "127.0.0.1:9020"
		request.RemoteAddr = peer
		if peer == proxy {
			request.Header.Set("X-Forwarded-For", forwardedFor("203.0.113.9"))
		}
		if authorization != "" {
			request.Header.Set("Authorization", authorization)
		}
		return request
	}
	signed := func(peer, token string) *http.Request {
		presentation := presentEdgeLB(t, caller, http.MethodGet, "/v1/sessions", token, "")
		if peer == proxy {
			return presentation.through(peer, forwardedFor("203.0.113.9"))
		}
		return presentation.through(peer)
	}
	const spaceless, tabbed, unknown = "token-written-with-no-scheme", "token-after-a-tab", "access-token-the-broker-does-not-know"
	unknownThroughProxy := signed(proxy, unknown)
	for _, row := range []struct {
		what    string
		handler http.Handler
		request *http.Request
		want    int
	}{
		{"no credential through the proxy", open, plain(proxy, "/v1/sessions", ""), http.StatusUnauthorized},
		{"the shared Envoy bearer through the proxy", bearer, plain(proxy, "/v1/sessions", "Bearer "+shared), http.StatusUnauthorized},
		{"a credential of one word through the proxy", open, plain(proxy, "/v1/sessions", spaceless), http.StatusUnauthorized},
		{"a credential after a tab through the proxy", open, plain(proxy, "/v1/sessions", "Bearer\t"+tabbed), http.StatusUnauthorized},
		{"a broker token the broker does not know, through the proxy", open, unknownThroughProxy, http.StatusUnauthorized},
		{"a broker token through the proxy, on the open listener", open, signed(proxy, edgeLBToken), http.StatusNoContent},
		{"a broker token through the proxy, beside the shared bearer", bearer, signed(proxy, edgeLBToken), http.StatusNoContent},
		{"no credential from a peer that is no trusted proxy", open, plain(direct, "/v1/sessions", ""), http.StatusNoContent},
		{"the shared Envoy bearer from a peer that is no trusted proxy", bearer, plain(direct, "/v1/sessions", "Bearer "+shared), http.StatusNoContent},
		{"a broker token the broker does not know, from a peer that is no trusted proxy", open, signed(direct, unknown), http.StatusUnauthorized},
		{"the health path through the proxy", open, plain(proxy, "/healthz", ""), http.StatusNoContent},
	} {
		recorder := httptest.NewRecorder()
		row.handler.ServeHTTP(recorder, row.request)
		if recorder.Code != row.want {
			t.Errorf("%s: status %d, want %d: %s", row.what, recorder.Code, row.want, recorder.Body.String())
		}
	}
	for _, credential := range []string{shared, spaceless, tabbed, unknown, unknownThroughProxy.Header.Get("DPoP")} {
		if strings.Contains(logs.String(), credential) {
			t.Errorf("the refusal log repeats a credential it refused:\n%s", logs.String())
		}
	}
	for _, want := range []string{`"presented":"none"`, `"presented":"bearer"`, `"presented":"other"`, `"presented":"dpop"`, `"reason":"not_active"`} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("no refusal line carries %s:\n%s", want, logs.String())
		}
	}
	refused := strings.Split(strings.TrimSpace(logs.Lines("listener: request through a trusted proxy without a broker token")), "\n")
	if len(refused) != 5 {
		t.Errorf("%d refusal lines, want one for each of the five requests through the proxy refused:\n%s", len(refused), logs.String())
	}
	for _, line := range refused {
		assertRecordFields(t, soleRecord(t, line), map[string]any{"caller": "203.0.113.9"})
	}
	scrape := httptest.NewRecorder()
	met.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if want := `envoy_listener_proxy_refusals_total{path="/v1/sessions"} 5`; !strings.Contains(scrape.Body.String(), want) {
		t.Errorf("the refusals counted are not %s:\n%s", want, scrape.Body.String())
	}
}

func TestTrustedProxyRangesAreReadAndRefusedNamingTheEntry(t *testing.T) {
	t.Parallel()
	ranges, err := parseTrustedProxyRanges(" 10.129.0.0/23 , 2001:db8::/64")
	if want := []netip.Prefix{trustedProxyRange, netip.MustParsePrefix("2001:db8::/64")}; err != nil || !slices.Equal(ranges, want) {
		t.Errorf("two ranges: %v, error %v; want %v", ranges, err, want)
	}
	for _, blank := range []string{"", "  "} {
		if ranges, err := parseTrustedProxyRanges(blank); err != nil || ranges != nil {
			t.Errorf("%q: %v, error %v; want none and no error", blank, ranges, err)
		}
	}
	for _, tc := range []struct{ value, want string }{
		{"not-a-cidr", "ENVOY_TRUSTED_PROXY_RANGES entry 1 of 1 must be a CIDR"},
		{"10.129.0.0/23,,2001:db8::/64", "ENVOY_TRUSTED_PROXY_RANGES entry 2 of 3 is empty"},
		{"10.129.0.7/23", "ENVOY_TRUSTED_PROXY_RANGES entry 1 of 1 must be written as the network it names, 10.129.0.0/23"},
		{"10.129.0.0/23,::ffff:10.129.0.0/119", "ENVOY_TRUSTED_PROXY_RANGES entry 2 of 2 is an IPv4-mapped IPv6 prefix"},
		{"0.0.0.0/0", "ENVOY_TRUSTED_PROXY_RANGES entry 1 of 1 trusts every peer's X-Forwarded-For"},
		{"10.129.0.0/23,::/0", "ENVOY_TRUSTED_PROXY_RANGES entry 2 of 2 trusts every peer's X-Forwarded-For"},
	} {
		if _, err := parseTrustedProxyRanges(tc.value); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: error %v, want one naming %q", tc.value, err, tc.want)
		}
	}
}
