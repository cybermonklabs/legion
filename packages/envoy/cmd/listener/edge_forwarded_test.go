package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"authelia.com/provider/oauth2/handler/rfc9449"
	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/ratelimit"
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

func edgeLBTokens(t *testing.T, brokerURL string, replay rfc9449.DPoPReplayStorage) *brokerTokens {
	t.Helper()
	frozen := time.Now()
	return listenerBrokerTokensOver(t, brokerURL, replay, func(options *ciphertoken.Options) {
		options.AddressLimit = ratelimit.Limit{Every: time.Hour, Burst: 2}
		options.Now = func() time.Time { return frozen }
	})
}

func edgeLBAuth(tokens *brokerTokens, logger *logging.Logger) listenerAPIAuth {
	return listenerAPIAuth{brokers: tokens, trustedProxies: forwardingProxies(true, nil), logger: logger}
}

var noContent = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })

type edgeLBSender struct {
	t       *testing.T
	caller  *ciphertokentest.Caller
	broker  *ciphertokentest.StubBroker
	handler http.Handler
	junk    int
}

func newEdgeLBSender(t *testing.T, logged io.Writer) *edgeLBSender {
	t.Helper()
	if logged == nil {
		logged = io.Discard
	}
	caller := ciphertokentest.NewCaller(t)
	broker := edgeLBBroker(t, caller)
	handler := apiAuth(edgeLBAuth(edgeLBTokens(t, broker.Server.URL, &spentProofsInMemory{}), logging.NewWithWriter("test-machine", logged)), noContent)
	return &edgeLBSender{t: t, caller: caller, broker: broker, handler: handler}
}

func (s *edgeLBSender) send(token, peer string, forwarded ...string) *httptest.ResponseRecorder {
	s.t.Helper()
	if token == "" {
		s.junk++
		token = fmt.Sprintf("junk-token-%d", s.junk)
	}
	recorder := httptest.NewRecorder()
	s.handler.ServeHTTP(recorder, presentEdgeLB(s.t, s.caller, http.MethodGet, "/v1/sessions", token, "").through(peer, forwarded...))
	return recorder
}

func TestEdgeForwardedAddressKeysEachCallersOwnBucket(t *testing.T) {
	t.Parallel()
	sender := newEdgeLBSender(t, nil)
	for _, step := range []struct {
		what        string
		token, peer string
		forwarded   string
		want        int
	}{
		{what: "the stranger's first junk token", peer: "35.191.7.7:40001", forwarded: "198.51.100.1", want: http.StatusUnauthorized},
		{what: "the stranger's second junk token", peer: "35.191.7.7:40002", forwarded: "198.51.100.1", want: http.StatusUnauthorized},
		{what: "the stranger's third junk token, past its bucket", peer: "35.191.7.7:40003", forwarded: "198.51.100.1", want: http.StatusTooManyRequests},
		{what: "the collaborator through the same proxy", token: edgeLBToken, peer: "35.191.7.7:40004", forwarded: "203.0.113.9", want: http.StatusNoContent},
		{what: "the stranger through a proxy of the other range", peer: "130.211.1.2:40005", forwarded: "198.51.100.1", want: http.StatusTooManyRequests},
		{what: "an IPv6 stranger's first junk token", peer: "35.191.7.8:40006", forwarded: "2001:db8:1:2::1", want: http.StatusUnauthorized},
		{what: "its second, from another address of its /64", peer: "35.191.7.8:40007", forwarded: "2001:db8:1:2::2", want: http.StatusUnauthorized},
		{what: "its third, from a third address of its /64", peer: "35.191.7.8:40008", forwarded: "2001:db8:1:2::ff", want: http.StatusTooManyRequests},
		{what: "a caller of the next /64 through the same proxy", peer: "35.191.7.8:40009", forwarded: "2001:db8:1:3::1", want: http.StatusUnauthorized},
		{what: "the first stranger written as IPv6, through a proxy written as IPv6", peer: "[::ffff:35.191.7.9]:40010", forwarded: "::ffff:198.51.100.1", want: http.StatusTooManyRequests},
		{what: "the first stranger through a proxy whose address carries a zone", peer: "[::ffff:35.191.7.10%eth0]:40011", forwarded: "198.51.100.1", want: http.StatusTooManyRequests},
		{what: "the first stranger through Google's IPv6 proxy range", peer: "[2600:2d00:1:1::5]:40012", forwarded: "198.51.100.1", want: http.StatusTooManyRequests},
		{what: "a peer just outside that range, forwarded for the first stranger", peer: "[2600:2d00:1:2::5]:40013", forwarded: "198.51.100.1", want: http.StatusUnauthorized},
	} {
		if got := sender.send(step.token, step.peer, forwardedFor(step.forwarded)).Code; got != step.want {
			t.Errorf("%s (peer %s, forwarded for %s): status %d, want %d", step.what, step.peer, step.forwarded, got, step.want)
		}
	}
}

func TestEdgeForwardedAddressFromAnyOtherPeerChoosesNothing(t *testing.T) {
	t.Parallel()
	sender := newEdgeLBSender(t, nil)
	for _, step := range []struct {
		what        string
		token, peer string
		forwarded   []string
		want        int
	}{
		{what: "a spoofer naming the collaborator's address", peer: "192.0.2.10:40001", forwarded: []string{forwardedFor("203.0.113.9")}, want: http.StatusUnauthorized},
		{what: "its second junk token, naming it again", peer: "192.0.2.10:40002", forwarded: []string{forwardedFor("203.0.113.9")}, want: http.StatusUnauthorized},
		{what: "its third, naming an address of its choice", peer: "192.0.2.10:40003", forwarded: []string{forwardedFor("198.51.100.77")}, want: http.StatusTooManyRequests},
		{what: "the collaborator behind Google's proxy, whose address the spoofer named", token: edgeLBToken, peer: "35.191.7.7:40004", forwarded: []string{forwardedFor("203.0.113.9")}, want: http.StatusNoContent},
		{what: "another peer's two lines", token: edgeLBToken, peer: "192.0.2.11:40005", forwarded: []string{"203.0.113.50", forwardedFor("203.0.113.51")}, want: http.StatusNoContent},
		{what: "another peer's line of one entry", token: edgeLBToken, peer: "192.0.2.12:40006", forwarded: []string{"203.0.113.52"}, want: http.StatusNoContent},
	} {
		if got := sender.send(step.token, step.peer, step.forwarded...).Code; got != step.want {
			t.Errorf("%s (peer %s, X-Forwarded-For %q): status %d, want %d", step.what, step.peer, step.forwarded, got, step.want)
		}
	}
}

func TestEdgeForwardedAddressRefusesWhatGoogleDidNotForward(t *testing.T) {
	t.Parallel()
	var edgeLogged, trustedLogged markedLog
	for _, behind := range []struct {
		name   string
		sender *edgeLBSender
		logged *markedLog
		peer   string
	}{
		{name: "the edge behind Google's front end", sender: newEdgeLBSender(t, &edgeLogged), logged: &edgeLogged, peer: "35.191.7.7"},
		{name: "a listener behind a trusted proxy", sender: newTrustedProxySender(t, &trustedLogged), logged: &trustedLogged, peer: "10.129.0.7"},
	} {
		for i, tc := range []struct {
			name      string
			forwarded []string
		}{
			{name: "no X-Forwarded-For"},
			{name: "two lines", forwarded: []string{"198.51.100.9", forwardedFor("203.0.113.9")}},
			{name: "one entry", forwarded: []string{"203.0.113.9"}},
			{name: "an empty entry", forwarded: []string{" , " + edgeLBAddress}},
			{name: "an entry that is no address", forwarded: []string{"unknown, " + edgeLBAddress}},
		} {
			behind.logged.Reset()
			asked := behind.sender.broker.Count()
			recorder := behind.sender.send(edgeLBToken, net.JoinHostPort(behind.peer, strconv.Itoa(40001+i)), tc.forwarded...)
			if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), "X-Forwarded-For") {
				t.Errorf("%s, %s: status %d body %s, want 400 naming X-Forwarded-For", behind.name, tc.name, recorder.Code, recorder.Body.String())
			}
			if got := behind.sender.broker.Count(); got != asked {
				t.Errorf("%s, %s: the broker was asked %d times about a request the listener refused", behind.name, tc.name, got-asked)
			}
			if !strings.Contains(behind.logged.String(), "listener: request from a forwarding proxy without the address it forwards") {
				t.Errorf("%s, %s: the refusal logged no line saying why: %s", behind.name, tc.name, behind.logged.String())
			}
		}
		if recorder := behind.sender.send(edgeLBToken, net.JoinHostPort(behind.peer, "40100"), "203.0.113.9,"+edgeLBAddress); recorder.Code != http.StatusNoContent {
			t.Errorf("%s, the balancer's own line: status %d body %s, want 204", behind.name, recorder.Code, recorder.Body.String())
		}
	}
}

func TestEdgeAgentTokenChecksTheForwardedAddressBeforeDispatch(t *testing.T) {
	t.Parallel()
	token := testAgentToken()
	calls := 0
	dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") != bearerPrefix+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{"kind":"agent","owner":"person","token_id":"token-id","projects":["TEST"]}`)
	}))
	defer dispatch.Close()
	admission := agenttoken.New(agenttoken.Options{DispatchURL: dispatch.URL, HTTPClient: dispatch.Client()})
	handler := apiAuth(listenerAPIAuth{edgeTokens: admission, logger: logging.NewWithWriter("test", io.Discard)}, noContent)
	send := func(peer, forwarded string) int {
		rec := httptest.NewRecorder()
		req := edgeAgentRequest(http.MethodGet, token, "/v1/sessions", "")
		req.RemoteAddr = peer
		if forwarded != "" {
			req.Header.Set("X-Forwarded-For", forwarded)
		}
		handler.ServeHTTP(rec, req)
		return rec.Code
	}
	if got := send("35.191.7.7:40001", ""); got != http.StatusBadRequest || calls != 0 {
		t.Fatalf("request from the proxy without a forwarded address: status=%d, Dispatch calls=%d", got, calls)
	}
	if got := send("35.191.7.7:40001", forwardedFor("203.0.113.9")); got != http.StatusNoContent || calls != 1 {
		t.Fatalf("request with a forwarded address: status=%d, Dispatch calls=%d", got, calls)
	}
}

func TestEdgeForwardedAddressIsReadByTheEdgeAlone(t *testing.T) {
	t.Parallel()
	sender := newEdgeLBSender(t, nil)
	sender.handler = apiAuth(listenerAPIAuth{brokers: edgeLBTokens(t, sender.broker.Server.URL, &spentProofsInMemory{}),
		logger: logging.NewWithWriter("test-machine", io.Discard)}, noContent)
	for _, step := range []struct {
		what        string
		token, peer string
		forwarded   []string
		want        int
	}{
		{what: "two lines from Google's range", token: edgeLBToken, peer: "35.191.7.7:40001", forwarded: []string{"198.51.100.9", forwardedFor("203.0.113.9")}, want: http.StatusNoContent},
		{what: "a junk token forwarded for one address", peer: "35.191.7.8:40002", forwarded: []string{forwardedFor("198.51.100.1")}, want: http.StatusUnauthorized},
		{what: "a second, forwarded for it again", peer: "35.191.7.8:40003", forwarded: []string{forwardedFor("198.51.100.1")}, want: http.StatusUnauthorized},
		{what: "a third from the same proxy, forwarded for another address", peer: "35.191.7.8:40004", forwarded: []string{forwardedFor("198.51.100.2")}, want: http.StatusTooManyRequests},
	} {
		if got := sender.send(step.token, step.peer, step.forwarded...).Code; got != step.want {
			t.Errorf("%s (peer %s, X-Forwarded-For %q): status %d, want %d", step.what, step.peer, step.forwarded, got, step.want)
		}
	}
}

var trustedProxyRange = netip.MustParsePrefix("10.129.0.0/23")

func newTrustedProxySender(t *testing.T, logged io.Writer) *edgeLBSender {
	t.Helper()
	if logged == nil {
		logged = io.Discard
	}
	sender := newEdgeLBSender(t, nil)
	sender.handler = apiAuth(listenerAPIAuth{brokers: edgeLBTokens(t, sender.broker.Server.URL, &spentProofsInMemory{}),
		trustedProxies: []netip.Prefix{trustedProxyRange}, logger: logging.NewWithWriter("test-machine", logged)}, noContent)
	return sender
}

func TestATrustedProxysForwardedAddressKeysEachCallersOwnBucket(t *testing.T) {
	t.Parallel()
	sender := newTrustedProxySender(t, nil)
	const stranger, collaborator = "198.51.100.1", "203.0.113.9"
	spoofed := collaborator + ", " + forwardedFor(stranger)
	for _, step := range []struct {
		what, token, peer, forwarded string
		want                         int
	}{
		{what: "the stranger's first junk token", peer: "10.129.0.7:40001", forwarded: forwardedFor(stranger), want: http.StatusUnauthorized},
		{what: "its second, through another proxy of the range", peer: "10.129.1.8:40002", forwarded: forwardedFor(stranger), want: http.StatusUnauthorized},
		{what: "its third, writing the collaborator's address left of its own", peer: "10.129.0.7:40003", forwarded: spoofed, want: http.StatusTooManyRequests},
		{what: "its fourth, writing it again", peer: "10.129.0.7:40004", forwarded: spoofed, want: http.StatusTooManyRequests},
		{what: "the collaborator through the same proxy", token: edgeLBToken, peer: "10.129.0.7:40005", forwarded: forwardedFor(collaborator), want: http.StatusNoContent},
		{what: "a peer just past the range, naming the stranger", peer: "10.129.2.1:40006", forwarded: forwardedFor(stranger), want: http.StatusUnauthorized},
		{what: "a peer outside the range, naming the stranger", peer: "192.0.2.10:40007", forwarded: forwardedFor(stranger), want: http.StatusUnauthorized},
		{what: "Google's front end, which only an edge trusts, naming the stranger", peer: "35.191.7.7:40008", forwarded: forwardedFor(stranger), want: http.StatusUnauthorized},
	} {
		if got := sender.send(step.token, step.peer, step.forwarded).Code; got != step.want {
			t.Errorf("%s (peer %s, X-Forwarded-For %q): status %d, want %d", step.what, step.peer, step.forwarded, got, step.want)
		}
	}
}

func TestATrustedProxysForwardedAddressIsTheRecordedCaller(t *testing.T) {
	t.Parallel()
	const (
		token = "access-token-of-a-session-behind-the-proxy"
		line  = "203.0.113.200, 203.0.113.9, " + edgeLBAddress
	)
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	broker.Says(token, sessionAnswer("ses_behind_the_proxy", "person@example.com", caller.JKT()))
	for _, row := range []struct {
		what, peer, token, want string
		status                  int
	}{
		{"a broker token behind a trusted proxy", "10.129.0.7:40001", token, "203.0.113.9", http.StatusForbidden},
		{"no credential behind a trusted proxy", "10.129.0.7:40002", "", "203.0.113.9", http.StatusUnauthorized},
		{"a broker token from a peer outside the ranges", "192.0.2.10:40003", token, "192.0.2.10:40003", http.StatusForbidden},
	} {
		t.Run(row.what, func(t *testing.T) {
			logs := &logtest.Buffer{}
			auth := listenerAPIAuth{brokers: listenerBrokerTokens(t, broker), trustedProxies: []netip.Prefix{trustedProxyRange}, logger: logging.NewWithWriter("test", logs)}
			gate := newStartingGate("v1", auth.logger)
			auth.route = gate.route
			routes := http.NewServeMux()
			registerV1Routes(routes, &listenerDeps{}, "test", auth.logger)
			gate.open(routes)
			mux := http.NewServeMux()
			mux.Handle("/v1/", v1API(auth, gate))
			request := postMessageCallerJSON(publishRoute, callerTestBody)
			if row.token != "" {
				request = brokerTokenRequest(t, caller, http.MethodPost, publishRoute, row.token, callerTestBody)
			}
			request.RemoteAddr = row.peer
			request.Header.Set("X-Forwarded-For", line)
			recorder := httptest.NewRecorder()
			mux.ServeHTTP(recorder, request)
			if recorder.Code != row.status {
				t.Fatalf("status %d, want %d: %s", recorder.Code, row.status, recorder.Body.String())
			}
			assertRecordFields(t, soleRecord(t, logs.Lines(`"msg":"listener publish"`)), map[string]any{"peer": row.want})
			if row.status == http.StatusUnauthorized {
				assertRecordFields(t, soleRecord(t, logs.Lines("listener: request through a trusted proxy without a broker token")), map[string]any{"caller": row.want})
			}
		})
	}
}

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
