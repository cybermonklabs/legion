package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

const (
	e2eCanonical     = "https://a.example.test"
	e2eServed        = "https://b.example.test"
	e2eFormer        = "https://old.example.test"
	e2eOther         = "https://other.example.test"
	e2eClusterHost   = "dispatch.test-ns.svc.cluster.local:8766"
	e2eClusterOrigin = "http://" + e2eClusterHost
)

var e2eHosts = []string{"a.example.test", "b.example.test", "old.example.test", "other.example.test"}

const (
	e2eCallerSeven = "127.0.0.7"
	e2eCallerEight = "127.0.0.8"
	e2eForwardRule = "10.128.0.99"
)

const (
	e2ePerson  = "ada@example.test"
	e2eGroup   = "served-addresses-e2e-people"
	e2eBrowser = "Mozilla/5.0 (X11; Linux x86_64) served-addresses-e2e browser"
)

const (
	e2eBrokerToken  = "served-addresses-e2e-agent"
	e2eProxiedToken = "served-addresses-e2e-proxied-agent"
)

const e2ePreviousToken = "served-addresses-e2e-previous-shared"

const e2ePreviousTokenLine = "dispatch: request authenticated with a previous shared agent token"

const e2eSession = "0195d1a0-5491-7000-8000-00000000e2e0"

func e2eWrite(fields map[string]any) string {
	fields["actor"] = map[string]string{"kind": "session", "id": e2eSession}
	body, _ := json.Marshal(fields)
	return string(body)
}

const e2eAccountToken = "dispatch-account-token\n"

type e2eClient struct {
	id, secret, callback string
}

type e2eRig struct {
	pool                  *x509.CertPool
	caPEM                 []byte
	serving               tls.Certificate
	broker                *ciphertokentest.StubBroker
	accountToken          string
	issuer                string
	atServed, atCanonical e2eClient
	agent                 *ciphertokentest.Caller
	brokerTokenGiveUp     string
	binary                string
}

func newE2ERig(t *testing.T) *e2eRig {
	t.Helper()
	rig := &e2eRig{broker: ciphertokentest.NewStubBroker(t), accountToken: writeFile(t, "account-token", e2eAccountToken), agent: ciphertokentest.NewCaller(t), brokerTokenGiveUp: clock.DeadlineAt(testwait.GiveUpAt(t)).String()}
	rig.pool, rig.caPEM, rig.serving = e2eCertificates(t)
	rig.holds("served-agents", e2eBrokerToken, rig.agent)
	rig.atServed = e2eClient{id: "dispatch-at-b", secret: e2eRandom(t), callback: e2eServed + "/auth/callback"}
	rig.atCanonical = e2eClient{id: "dispatch-at-a", secret: e2eRandom(t), callback: e2eCanonical + "/auth/callback"}
	rig.issuer = e2eStartIssuer(t, rig.atServed, rig.atCanonical)
	return rig
}

func (r *e2eRig) holds(service, token string, caller *ciphertokentest.Caller) {
	r.broker.Says(token, ciphertoken.Introspection{
		Active: true, Session: service + "-session", Service: service, ProjectScope: cipheroauth.ProjectScopePerson,
		Scope: "dispatch.write", ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8)), ClientID: cipheroauth.ExchangeClientID, Thumbprint: caller.JKT(),
	})
}

func e2eRandom(t *testing.T) string {
	t.Helper()
	secret := make([]byte, 16)
	if _, err := rand.Read(secret); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(secret)
}

func e2eCertificates(t *testing.T) (*x509.CertPool, []byte, tls.Certificate) {
	t.Helper()
	authority, authorityKey := newTestAuthority(t)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: e2eHosts[0]}, DNSNames: e2eHosts,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leaf, err := x509.CreateCertificate(rand.Reader, template, authority, &key.PublicKey, authorityKey)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(authority)
	return pool, certificatePEM(authority), tls.Certificate{Certificate: [][]byte{leaf, authority.Raw}, PrivateKey: key}
}

var e2eIssuerListening = regexp.MustCompile(`issuer listening url=(\S+)`)

func e2eStartIssuer(t *testing.T, clients ...e2eClient) string {
	t.Helper()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "dev-oidc-issuer", Dir: "../dev-oidc-issuer"})
	dir := t.TempDir()
	var args []string
	for _, client := range clients {
		file := filepath.Join(dir, client.id+".secret")
		if err := os.WriteFile(file, []byte(client.secret), 0o600); err != nil {
			t.Fatal(err)
		}
		args = append(args, "--code-flow", client.id+"="+file+"="+client.callback)
	}
	args = append(args, "--sign-in-as", e2ePerson, "--sign-in-group", e2eGroup)
	cmd := exec.Command(binary, args...)
	cmd.Dir, cmd.Env = dir, []string{"HOME=" + dir, "PATH=" + os.Getenv("PATH")}
	issuer := cmdtest.Start(t, "dev-oidc-issuer", cmd)
	issuer.WaitForOutput(t, "issuer listening url=")
	match := e2eIssuerListening.FindStringSubmatch(issuer.Output.String())
	if match == nil {
		t.Fatalf("dev-oidc-issuer named no URL:\n%s", issuer.Output.String())
	}
	return match[1]
}

func (r *e2eRig) settings(client e2eClient) map[string]string {
	return map[string]string{
		"DISPATCH_IDENTITY":                         "cookie",
		"DISPATCH_SERVER_URL":                       e2eCanonical,
		"DISPATCH_SIGNIN_ISSUER":                    r.issuer,
		"DISPATCH_SIGNIN_CLIENT_ID":                 client.id,
		"DISPATCH_SIGNIN_CLIENT_SECRET":             client.secret,
		"DISPATCH_SIGNIN_GROUP":                     e2eGroup,
		"DISPATCH_AGENT_SECRETS_URL":                r.broker.Server.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": r.accountToken,
		"DISPATCH_TEST_BROKER_TOKEN_GIVE_UP":        r.brokerTokenGiveUp,
	}
}

func (r *e2eRig) servedSettings() map[string]string {
	settings := r.settings(r.atServed)
	settings["DISPATCH_SERVED_ORIGINS"] = e2eServed
	settings["DISPATCH_FORMER_ORIGINS"] = e2eFormer
	return settings
}

type e2eServer struct {
	rig           *e2eRig
	process       *dispatchProcess
	frontDoor     string
	caller, local *http.Client
	seeded        bool
	issues        map[string]string
}

func (r *e2eRig) start(t *testing.T, settings map[string]string) *e2eServer {
	t.Helper()
	return r.startWithNATS(t, settings, "")
}

func (r *e2eRig) startWithNATS(t *testing.T, settings map[string]string, natsURL string) *e2eServer {
	t.Helper()
	database := storetest.Open(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		Binary: r.binary, Env: settings, NATSURL: natsURL, Without: []string{"DISPATCH_IDENTITY_HEADER_TRUSTED"},
	})
	process.waitHealthy(t)
	server := &e2eServer{rig: r, process: process, issues: map[string]string{}}
	backend, err := url.Parse(process.url(""))
	if err != nil {
		t.Fatal(err)
	}
	server.frontDoor = r.serveFrontDoor(t, backend)
	server.caller = r.client(t, server.frontDoor, e2eCallerSeven, nil)
	server.local = r.client(t, "", "127.0.0.1", nil)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the output of envoy-dispatch:\n%s", process.Output.String())
		}
	})
	return server
}

func (r *e2eRig) serveFrontDoor(t *testing.T, backend *url.URL) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dialer := &net.Dialer{LocalAddr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)}, Timeout: 10 * time.Second}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(request *httputil.ProxyRequest) {
			request.SetURL(backend)
			request.Out.Host = request.In.Host
			for _, name := range []string{"X-Forwarded-Host", "Forwarded"} {
				if values := request.In.Header.Values(name); len(values) > 0 {
					request.Out.Header[name] = slices.Clone(values)
				}
			}
			client, _, _ := net.SplitHostPort(request.In.RemoteAddr)
			forwarded := append(slices.Clone(request.In.Header.Values("X-Forwarded-For")), client, e2eForwardRule)
			request.Out.Header.Set("X-Forwarded-For", strings.Join(forwarded, ", "))
			request.Out.Header.Set("X-Forwarded-Proto", "https")
		},
		Transport: &http.Transport{DialContext: dialer.DialContext},
	}
	server := &http.Server{
		Handler:           proxy,
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{r.serving}},
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() { _ = server.ServeTLS(listener, "", "") }()
	t.Cleanup(func() { _ = server.Close() })
	return listener.Addr().String()
}

func (r *e2eRig) client(t *testing.T, frontDoor, from string, jar http.CookieJar) *http.Client {
	t.Helper()
	dialer := &net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(from)}, Timeout: 10 * time.Second}
	transport := &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: r.pool},
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			if host, port, err := net.SplitHostPort(address); err == nil && port == "443" && strings.HasSuffix(strings.ToLower(host), ".example.test") {
				address = frontDoor
			}
			return dialer.DialContext(ctx, network, address)
		},
	}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{
		Jar: jar, Transport: transport, Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func (s *e2eServer) send(t *testing.T, client *http.Client, method, target string, header http.Header, body string) httpAnswer {
	t.Helper()
	return s.exchange(t, client, method, target, "", header, body)
}

func (s *e2eServer) direct(t *testing.T, method, path, host string, header http.Header, body string) httpAnswer {
	t.Helper()
	return s.exchange(t, s.local, method, s.process.url(path), host, header, body)
}

func (s *e2eServer) exchange(t *testing.T, client *http.Client, method, target, host string, header http.Header, body string) httpAnswer {
	t.Helper()
	var content io.Reader
	if body != "" {
		content = strings.NewReader(body)
	}
	request, err := http.NewRequest(method, target, content)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	for name, values := range header {
		request.Header[name] = values
	}
	if host != "" {
		request.Host = host
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("%s %s: read the answer: %v", method, target, err)
	}
	return httpAnswer{status: response.StatusCode, header: response.Header, body: answer}
}

func e2eSummary(answer httpAnswer) string {
	var body struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	summary := strconv.Itoa(answer.status)
	if json.Unmarshal(answer.body, &body) == nil {
		switch {
		case body.Code != "":
			return summary + " " + body.Code
		case body.Error != "":
			return summary + " " + body.Error
		}
	}
	return summary
}

type e2eObservation struct {
	request, answer, want string
}

func requireObservations(t *testing.T, observed []e2eObservation) {
	t.Helper()
	for _, observation := range observed {
		t.Logf("%s: %s", observation.request, observation.answer)
		if observation.answer != observation.want {
			t.Errorf("%s answered %s, want %s", observation.request, observation.answer, observation.want)
		}
	}
}

const (
	e2eWritten        = "201"
	e2eOriginRefused  = "403 ORIGIN_REFUSED"
	e2eProofRefused   = "401 BROKER_TOKEN_PROOF_INVALID"
	e2eWhoamiAnswered = "200"
)

func e2eAt(host, path string) string {
	name := strings.ToLower(host)
	if bare, _, err := net.SplitHostPort(name); err == nil {
		name = bare
	}
	return "https://" + strings.TrimSuffix(name, ".") + path
}

func (s *e2eServer) cookieWrite(t *testing.T, host, origin string, header http.Header, session *http.Cookie) httpAnswer {
	t.Helper()
	sent := header.Clone()
	if sent == nil {
		sent = http.Header{}
	}
	if origin != "" {
		sent.Set("Origin", origin)
	}
	sent.Set("Cookie", session.Name+"="+session.Value)
	return s.exchange(t, s.caller, http.MethodPost, e2eAt(host, "/api/v1/me/agent-tokens"), host, sent, `{"name":"a cookie write at `+host+`"}`)
}

func (s *e2eServer) servedCookieWrites(t *testing.T, session *http.Cookie) []e2eObservation {
	t.Helper()
	var observed []e2eObservation
	for _, write := range []struct{ origin, host string }{
		{e2eServed, "b.example.test"}, {e2eCanonical, "a.example.test"}, {e2eServed, "B.EXAMPLE.TEST"},
		{e2eServed, "b.example.test."}, {e2eServed, "b.example.test:443"},
	} {
		observed = append(observed, e2eObservation{
			request: fmt.Sprintf("(1) a cookie POST with Origin %s to Host %s", write.origin, write.host),
			answer:  e2eSummary(s.cookieWrite(t, write.host, write.origin, nil, session)),
			want:    e2eWritten,
		})
	}
	return observed
}

func (s *e2eServer) forwardedHeaderWrites(t *testing.T, session *http.Cookie) []e2eObservation {
	t.Helper()
	return []e2eObservation{
		{
			request: "(2) a cookie POST with Origin " + e2eCanonical + " to Host b.example.test",
			answer:  e2eSummary(s.cookieWrite(t, "b.example.test", e2eCanonical, nil, session)),
			want:    e2eOriginRefused,
		},
		{
			request: "(2) a cookie POST with Origin " + e2eServed + " and X-Forwarded-Host b.example.test to Host a.example.test",
			answer:  e2eSummary(s.cookieWrite(t, "a.example.test", e2eServed, http.Header{"X-Forwarded-Host": {"b.example.test"}}, session)),
			want:    e2eOriginRefused,
		},
		{
			request: "(2) a cookie POST with Origin " + e2eServed + " to Host b.example.test:8443",
			answer:  e2eSummary(s.cookieWrite(t, "b.example.test:8443", e2eServed, nil, session)),
			want:    e2eOriginRefused,
		},
	}
}

type e2eSignIn struct {
	started, authorized, called string
	cookie                      *http.Cookie
	beforeCallback              int
}

func (s *e2eServer) signIn(t *testing.T, host string) e2eSignIn {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	browser := s.rig.client(t, s.frontDoor, e2eCallerSeven, jar)
	header := http.Header{"User-Agent": {e2eBrowser}}
	start := testwait.Until(t, "the sign-in's start at "+host+" to reach the issuer", func() (httpAnswer, bool) {
		answer := s.send(t, browser, http.MethodGet, "https://"+host+"/auth/start", header, "")
		return answer, answer.status != http.StatusServiceUnavailable
	})
	var signIn e2eSignIn
	signIn.started = e2eSummary(start)
	if start.status != http.StatusFound {
		return signIn
	}
	authorization, err := url.Parse(start.header.Get("Location"))
	if err != nil {
		t.Fatalf("the start at %s sent the browser to %q: %v", host, start.header.Get("Location"), err)
	}
	signIn.started += " redirect_uri=" + authorization.Query().Get("redirect_uri")
	authorized := s.send(t, browser, http.MethodGet, authorization.String(), header, "")
	signIn.authorized = e2eSummary(authorized)
	if authorized.status != http.StatusFound {
		return signIn
	}
	callback, err := url.Parse(authorized.header.Get("Location"))
	if err != nil {
		t.Fatalf("the issuer sent the browser to %q: %v", authorized.header.Get("Location"), err)
	}
	signIn.authorized += " to " + callback.Scheme + "://" + callback.Host + callback.Path
	signIn.beforeCallback = len(s.process.Output.String())
	called := s.send(t, browser, http.MethodGet, callback.String(), header, "")
	signIn.called = e2eSummary(called) + "; no session cookie"
	for _, cookie := range (&http.Response{Header: called.header}).Cookies() {
		if cookie.Name == "dsession" && cookie.Value != "" && cookie.MaxAge >= 0 {
			signIn.cookie = cookie
			signIn.called = fmt.Sprintf("%s; session cookie %s with Domain %q", e2eSummary(called), cookie.Name, cookie.Domain)
		}
	}
	return signIn
}

func (s *e2eServer) servedSignIn(t *testing.T) ([]e2eObservation, *http.Cookie) {
	t.Helper()
	signIn := s.signIn(t, "b.example.test")
	return []e2eObservation{
		{"(3) GET /auth/start at Host b.example.test", signIn.started, "302 redirect_uri=" + e2eServed + "/auth/callback"},
		{"(3) the issuer's authorization of that redirect_uri", signIn.authorized, "302 to " + e2eServed + "/auth/callback"},
		{"(3) the callback the issuer sent the browser to", signIn.called, `302; session cookie dsession with Domain ""`},
	}, signIn.cookie
}

func e2eProof(t *testing.T, caller *ciphertokentest.Caller, origin, token string) http.Header {
	t.Helper()
	return signedProof(t, caller, http.MethodGet, origin+"/api/v1/whoami", token)
}

func runtimeSource(t *testing.T) string {
	t.Helper()
	dir, err := testcheckout.Find()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Clean(filepath.Join(dir, "../../../.."))
}

func runtimeFixture(t *testing.T, path string) string {
	t.Helper()
	if os.Getenv("TEST_SRCDIR") != "" {
		return testcheckout.Runfile(path)
	}
	return filepath.Join(runtimeSource(t), path)
}

const dispatchCLIEnv = "DISPATCH_TEST_CLI"

func e2eDispatchCLI(t *testing.T) (bun, cli string) {
	t.Helper()
	bun, err := hosttool.Path("bun")
	if err != nil {
		t.Fatalf("bun runs the dispatch command: %v", err)
	}
	root := os.Getenv("TEST_SRCDIR")
	if root == "" {
		return bun, runtimeFixture(t, "packages/envoy-client/bin/dispatch.ts")
	}
	bundle := filepath.FromSlash(os.Getenv(dispatchCLIEnv))
	if !filepath.IsLocal(bundle) {
		t.Fatalf("%s=%q must name the dispatch command's bundle under TEST_SRCDIR (%q)", dispatchCLIEnv, bundle, root)
	}
	return bun, filepath.Join(root, bundle, "dispatch.js")
}

func (s *e2eServer) servedProofs(t *testing.T) []e2eObservation {
	t.Helper()
	agent := s.rig.agent
	atServed := e2eProof(t, agent, e2eServed, e2eBrokerToken)
	first := e2eSummary(s.send(t, s.caller, http.MethodGet, e2eServed+"/api/v1/whoami", atServed, ""))
	again := e2eSummary(s.send(t, s.caller, http.MethodGet, e2eServed+"/api/v1/whoami", atServed, ""))
	cluster := e2eSummary(s.direct(t, http.MethodGet, "/api/v1/whoami", e2eClusterHost, e2eProof(t, agent, e2eServed, e2eBrokerToken), ""))
	other := e2eSummary(s.send(t, s.caller, http.MethodGet, e2eServed+"/api/v1/whoami", e2eProof(t, agent, e2eOther, e2eBrokerToken), ""))
	return []e2eObservation{
		{"(4) a broker-token request to Host b.example.test with a proof whose htu is " + e2eServed + "/api/v1/whoami", first, e2eWhoamiAnswered},
		{"(4) the same proof again", again, e2eProofRefused},
		{"(4) a request to Host " + e2eClusterHost + " with a proof whose htu is " + e2eServed + "/api/v1/whoami", cluster, e2eWhoamiAnswered},
		{"(4) a request to Host b.example.test with a proof whose htu is " + e2eOther + "/api/v1/whoami", other, e2eProofRefused},
	}
}

func (s *e2eServer) listedProofs(t *testing.T) []e2eObservation {
	t.Helper()
	agent := s.rig.agent
	listed := e2eSummary(s.direct(t, http.MethodGet, "/api/v1/whoami", e2eClusterHost, e2eProof(t, agent, e2eClusterOrigin, e2eBrokerToken), ""))
	served := e2eSummary(s.direct(t, http.MethodGet, "/api/v1/whoami", e2eClusterHost, e2eProof(t, agent, e2eServed, e2eBrokerToken), ""))
	return []e2eObservation{
		{"(4b) a request to Host " + e2eClusterHost + " with a proof whose htu is " + e2eClusterOrigin + "/api/v1/whoami", listed, e2eWhoamiAnswered},
		{"(4b) a request to Host " + e2eClusterHost + " with a proof whose htu is " + e2eServed + "/api/v1/whoami", served, e2eWhoamiAnswered},
	}
}

func (r *e2eRig) requireRefusedStart(t *testing.T, databaseURL, what string, settings map[string]string, naming string) {
	t.Helper()
	process := startDispatchProcessWith(t, databaseURL, dispatchOptions{
		Binary: r.binary, Env: settings, Without: []string{"DISPATCH_IDENTITY_HEADER_TRUSTED"},
	})
	served := testwait.Until(t, "Dispatch to exit or serve after a start with "+what, func() (bool, bool) {
		if logLine(listeningMessage).in(process.Output.String()) {
			return true, true
		}
		select {
		case <-process.Exited:
			return false, true
		default:
			return false, false
		}
	})
	if served {
		_ = process.Cmd.Process.Kill()
		testwait.Receive(t, "Dispatch to exit after the kill", process.Exited)
		t.Fatalf("a start with %s served, want a refusal naming %q before it serves:\n%s", what, naming, process.Output.String())
	}
	output := process.Output.String()
	code := process.Cmd.ProcessState.ExitCode()
	refusal := "none"
	for line := range strings.Lines(output) {
		if strings.Contains(line, naming) {
			refusal = strings.TrimSpace(line)
		}
	}
	t.Logf("a start with %s: exit %d; %s", what, code, refusal)
	if code == 0 || !strings.Contains(output, naming) || logLine(listeningMessage).in(output) {
		t.Errorf("a start with %s exited %d, want a refusal naming %q before it serves:\n%s", what, code, naming, output)
	}
}

func e2eStatus(answer httpAnswer) string { return strconv.Itoa(answer.status) }

func e2eLogFields(line dispatchlog.Line) map[string]string {
	fields := map[string]string{}
	for name := range line.Attrs {
		fields[name], _ = line.Field(name)
	}
	return fields
}

func (s *e2eServer) logLines(since int, message string) []map[string]string {
	output := s.process.Output.String()
	var lines []map[string]string
	for _, line := range s.process.linesOf(output[min(since, len(output)):]) {
		if line.Message == message {
			lines = append(lines, e2eLogFields(line))
		}
	}
	return lines
}

// TestTheServedAddressesLineReaderReadsEachBuildsLines reads, from the captured stderr of an earlier
// build's start with slog's text handler and of a start with logging.NewCloudHandler's JSON, as this
// tree's server writes, each the output of a start that served one GET /api/v1/whoami and one on the
// previous shared token, the fields c-l-proxy (3) reads of the request line and of the previous-token
// line.
func TestTheServedAddressesLineReaderReadsEachBuildsLines(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		fixture, host string
		earlierBuild  bool
	}{
		{"text.stderr", "127.0.0.1:17431", true},
		{"json.stderr", "127.0.0.1:17491", false},
	} {
		t.Run(row.fixture, func(t *testing.T) {
			t.Parallel()
			logged := &cmdtest.LockedBuffer{}
			_, _ = logged.Write([]byte(serverLinesFixture(t, row.fixture)))
			server := &e2eServer{process: &dispatchProcess{Process: &cmdtest.Process{Output: logged}, earlierBuild: row.earlierBuild}}
			for _, read := range []struct {
				message string
				want    map[string]string
			}{
				{accesslog.Message, map[string]string{"method": "GET", "path": "/api/v1/whoami", "host": row.host,
					"address": "127.0.0.1", "peer": "127.0.0.1", "user_agent": "curl/8.14.1", "status": "200"}},
				{e2ePreviousTokenLine, map[string]string{"entry": "2", "user_agent": "curl/8.14.1", "path": "/api/v1/whoami"}},
			} {
				lines := server.logLines(0, read.message)
				if len(lines) != 1 {
					t.Errorf("read %d lines of %q, want the one", len(lines), read.message)
					continue
				}
				for name, value := range read.want {
					if lines[0][name] != value {
						t.Errorf("the line of %q names %s %q, want %q: %v", read.message, name, lines[0][name], value, lines[0])
					}
				}
			}
		})
	}
}

func (s *e2eServer) waitForLine(t *testing.T, since int, message, what string, match func(map[string]string) bool) map[string]string {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the process to write a %q line for %s", message, what), func() (map[string]string, bool) {
		for _, line := range s.logLines(since, message) {
			if match(line) {
				return line, true
			}
		}
		return nil, false
	})
}

func (s *e2eServer) requestLineOf(t *testing.T, userAgent string) map[string]string {
	t.Helper()
	return s.waitForLine(t, 0, accesslog.Message, "the request whose user agent is "+userAgent, func(line map[string]string) bool {
		return line["user_agent"] == userAgent
	})
}

func (s *e2eServer) seed(t *testing.T, titles ...string) {
	t.Helper()
	if !s.seeded {
		if created := s.api(t, http.MethodPost, "/api/v1/projects", e2eWrite(map[string]any{"key": "SRV", "name": "Served addresses", "default_assignee": e2ePerson})); created.status != http.StatusCreated {
			t.Fatalf("create project SRV: %s", created)
		}
		s.seeded = true
	}
	for _, title := range titles {
		if s.issues[title] != "" {
			continue
		}
		created := s.api(t, http.MethodPost, "/api/v1/issues", e2eWrite(map[string]any{"project": "SRV", "title": title, "force": true}))
		var issue struct {
			Key string `json:"key"`
		}
		if created.status != http.StatusCreated || json.Unmarshal(created.body, &issue) != nil || issue.Key == "" {
			t.Fatalf("create issue %q: %s", title, created)
		}
		s.issues[title] = issue.Key
	}
}

func (s *e2eServer) api(t *testing.T, method, path, body string) httpAnswer {
	t.Helper()
	return s.send(t, s.caller, method, e2eCanonical+path, http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}}, body)
}

func (s *e2eServer) citedFrom(t *testing.T, ref string, keys, wanted []string) map[string]bool {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the references from %s to hold %v", ref, wanted), func() (map[string]bool, bool) {
		answer := s.api(t, http.MethodGet, "/api/v1/references?"+url.Values{"from": {ref}}.Encode(), "")
		if answer.status != http.StatusOK {
			t.Fatalf("GET /api/v1/references?from=%s: %s", ref, answer)
		}
		var graph struct {
			Edges []struct {
				Direction string `json:"direction"`
				Node      struct {
					Kind     string  `json:"kind"`
					ID       string  `json:"id"`
					Ref      string  `json:"ref"`
					IssueKey *string `json:"issue_key"`
				} `json:"node"`
			} `json:"edges"`
		}
		if err := json.Unmarshal(answer.body, &graph); err != nil {
			t.Fatalf("GET /api/v1/references?from=%s: %v: %s", ref, err, answer.body)
		}
		cited := map[string]bool{}
		for _, edge := range graph.Edges {
			for _, key := range keys {
				if edge.Direction == "out" && (edge.Node.Ref == "dispatch://"+key || edge.Node.Kind == "issue" && edge.Node.ID == key) {
					cited[key] = true
				}
			}
		}
		all := true
		for _, key := range wanted {
			all = all && cited[key]
		}
		return cited, all
	})
}

func (s *e2eServer) rebuildRefs(t *testing.T) string {
	t.Helper()
	environment := environmentMap(s.process.Cmd.Env)
	delete(environment, "DISPATCH_LISTEN_FD")
	output, err := dispatchCommand(t, s.process.Cmd.Path, environment, "rebuild-refs").CombinedOutput()
	if err != nil {
		t.Fatalf("envoy-dispatch rebuild-refs: %v:\n%s", err, output)
	}
	return strings.TrimSpace(string(output))
}

// If this test fails because it is brittle, delete it.
func TestServedAddressesLive(t *testing.T) {
	rig := newE2ERig(t)
	server := rig.start(t, rig.servedSettings())
	var session *http.Cookie
	requireSession := func(t *testing.T) {
		t.Helper()
		if session == nil {
			t.Fatal("no earlier sign-in at the served address set a session cookie")
		}
	}

	t.Run("c-l-record one request to each Host, then a browser sign-in at b.example.test", func(t *testing.T) {
		for index, host := range []string{
			"a.example.test", "b.example.test", "B.EXAMPLE.TEST", "b.example.test.", "b.example.test:443", "b.example.test:8443",
			"old.example.test", "other.example.test", e2eClusterHost,
		} {
			userAgent := fmt.Sprintf("served-addresses-e2e c-l-record request %d", index)
			header := http.Header{"User-Agent": {userAgent}}
			if host == e2eClusterHost {
				server.direct(t, http.MethodGet, "/auth/whoami", host, header, "")
			} else {
				server.exchange(t, server.caller, http.MethodGet, e2eAt(host, "/auth/whoami"), host, header, "")
			}
			line := server.requestLineOf(t, userAgent)
			t.Logf("GET /auth/whoami to Host %s: host=%q route=%s status=%s address=%s", host, line["host"], line["route"], line["status"], line["address"])
			if got, present := line["host"]; !present || got != host {
				t.Errorf("the dispatch: request line of a request to Host %s names host %q (present: %t), want the Host as the request wrote it", host, got, present)
			}
		}

		signIn := server.signIn(t, "b.example.test")
		if signIn.cookie == nil {
			t.Fatalf("the sign-in at b.example.test set no session cookie: start %s, authorization %s, callback %s", signIn.started, signIn.authorized, signIn.called)
		}
		session = signIn.cookie
		callback := server.waitForLine(t, signIn.beforeCallback, accesslog.Message, "the sign-in's callback", func(line map[string]string) bool {
			return line["path"] == "/auth/callback"
		})
		t.Logf("the callback's line: caller_kind=%s caller=%s host=%s user_agent=%q status=%s", callback["caller_kind"], callback["caller"], callback["host"], callback["user_agent"], callback["status"])
		for field, want := range map[string]string{"caller_kind": "user", "caller": e2ePerson, "host": "b.example.test", "user_agent": e2eBrowser, "status": "302"} {
			if callback[field] != want {
				t.Errorf("the sign-in callback's line names %s %q, want %q", field, callback[field], want)
			}
		}
		const after = "served-addresses-e2e c-l-record after the sign-in"
		server.send(t, server.caller, http.MethodGet, e2eServed+"/auth/whoami", http.Header{"User-Agent": {after}}, "")
		server.requestLineOf(t, after)
		server.process.awaitLinesQueuedSoFar(t)
		output := server.process.Output.String()
		var naming []string
		for line := range strings.Lines(output[signIn.beforeCallback:]) {
			if strings.Contains(line, e2ePerson) && len(accesslogtest.ShareLines(line)) == 0 {
				naming = append(naming, strings.TrimSpace(line))
			}
		}
		t.Logf("the lines written while the callback was served that name %s: %d:\n%s", e2ePerson, len(naming), strings.Join(naming, "\n"))
		if len(naming) != 1 {
			t.Errorf("the sign-in wrote %d lines naming %s, want its callback's request line alone:\n%s", len(naming), e2ePerson, strings.Join(naming, "\n"))
		}
	})

	t.Run("c-l-served (3) GET /auth/start at b.example.test and the sign-in it starts", func(t *testing.T) {
		observed, cookie := server.servedSignIn(t)
		requireObservations(t, observed)
		if cookie != nil {
			session = cookie
		}
	})

	t.Run("the runtime read: GET /auth/whoami at b.example.test names the origins the page reads", func(t *testing.T) {
		requireSession(t)
		answer := server.send(t, server.caller, http.MethodGet, e2eServed+"/auth/whoami", http.Header{"Cookie": {session.Name + "=" + session.Value}}, "")
		var whoami struct {
			Origins []string `json:"origins"`
		}
		if answer.status != http.StatusOK || json.Unmarshal(answer.body, &whoami) != nil {
			t.Fatalf("GET /auth/whoami at b.example.test with the session cookie: %s", answer)
		}
		t.Logf("GET /auth/whoami at Host b.example.test: origins %q", whoami.Origins)
		if want := []string{e2eCanonical, e2eServed, e2eFormer}; strings.Join(whoami.Origins, " ") != strings.Join(want, " ") {
			t.Errorf("GET /auth/whoami at b.example.test names origins %q, want %q: the canonical, the served and the former address", whoami.Origins, want)
		}
	})

	t.Run("c-l-served (1) a cookie write at each served address, by its Host alone", func(t *testing.T) {
		requireSession(t)
		requireObservations(t, server.servedCookieWrites(t, session))
	})

	t.Run("c-l-served (2) a cookie write an Origin or a forwarded header would choose another address for", func(t *testing.T) {
		requireSession(t)
		requireObservations(t, server.forwardedHeaderWrites(t, session))
	})

	t.Run("c-l-served (4) broker-token proofs naming the served address and another", func(t *testing.T) {
		requireObservations(t, server.servedProofs(t))
	})

	t.Run("c-l-served (4b) proofs at a DISPATCH_PROOF_ORIGINS origin", func(t *testing.T) {
		settings := rig.servedSettings()
		settings["DISPATCH_PROOF_ORIGINS"] = e2eClusterOrigin
		listed := rig.start(t, settings)
		requireObservations(t, listed.listedProofs(t))
		listed.process.Terminate(t)
		listed.process.WaitExit(t, "SIGTERM")
	})

	t.Run("c-l-served (7) the former address is not served", func(t *testing.T) {
		requireSession(t)
		get := func(path string) string {
			return e2eStatus(server.send(t, server.caller, http.MethodGet, e2eFormer+path, nil, ""))
		}
		requireObservations(t, []e2eObservation{
			{"(7) GET /auth/start at Host old.example.test", get("/auth/start"), "404"},
			{"(7) GET /auth/callback at Host old.example.test", get("/auth/callback?code=a-code&state=a-state"), "404"},
			{"(7) a cookie POST to Host old.example.test with Origin " + e2eFormer, e2eSummary(server.cookieWrite(t, "old.example.test", e2eFormer, nil, session)), e2eOriginRefused},
			{"(7) a cookie POST to Host old.example.test with Origin " + e2eCanonical, e2eSummary(server.cookieWrite(t, "old.example.test", e2eCanonical, nil, session)), e2eOriginRefused},
			{"(7) a cookie POST to Host old.example.test with no Origin and Sec-Fetch-Site: same-origin", e2eSummary(server.cookieWrite(t, "old.example.test", "", http.Header{"Sec-Fetch-Site": {"same-origin"}}, session)), e2eOriginRefused},
		})
	})

	t.Run("c-l-served (7) a document socket at the former address writes as no one", func(t *testing.T) {
		requireSession(t)
		const title = "Edited through a document socket"
		server.seed(t, title)
		written := server.api(t, http.MethodPost, "/api/v1/issues/"+server.issues[title]+"/artifacts", e2eWrite(map[string]any{"name": "socket.md", "content": "Before.\n"}))
		var document struct {
			Artifact struct {
				ID string `json:"id"`
			} `json:"artifact"`
		}
		if written.status != http.StatusCreated || json.Unmarshal(written.body, &document) != nil || document.Artifact.ID == "" {
			t.Fatalf("write the document: %s", written)
		}
		version := strconv.Itoa(pmdoc.SchemaVersion())
		scopeAt := func(host, authorization string) string {
			t.Helper()
			header := http.Header{"Host": {host}, "Origin": {"https://" + host}, "Cookie": {session.Name + "=" + session.Value}}
			if authorization != "" {
				header.Set("Authorization", authorization)
			}
			address := "ws" + strings.TrimPrefix(server.process.url("/ws/doc/"+document.Artifact.ID), "http") + "?schema_version=" + version + "&schema_creatable=" + strconv.Itoa(pmdoc.SchemaCreatable())
			peer, err := docspeer.DialContext(context.Background(), address, header, document.Artifact.ID, crdt.New())
			if err != nil {
				return "refused: " + err.Error()
			}
			defer peer.Close()
			scope, err := peer.Authenticate(version, 10*time.Second)
			if err != nil {
				return "refused: " + err.Error()
			}
			return scope
		}
		const basic = "Basic eDp5"
		served, former := scopeAt("b.example.test", ""), scopeAt("old.example.test", "")
		t.Logf("(7) a document socket with the session cookie at Host b.example.test: %s", served)
		t.Logf("(7) a document socket with the session cookie at Host old.example.test: %s", former)
		if served != "read-write" {
			t.Fatalf("the document socket at the served address answered %q, want read-write: the control's dial does not reach the room", served)
		}
		if former == "read-write" {
			t.Errorf("the document socket at the former address old.example.test was admitted read-write on the session cookie, so a page there writes as the person; want it refused or read-only")
		}
		for _, row := range []struct{ host, want string }{
			{"b.example.test", "401 UNAUTHORIZED"},
			{"old.example.test", e2eOriginRefused},
		} {
			headers := http.Header{"Host": {row.host}, "Origin": {"https://" + row.host},
				"Cookie": {session.Name + "=" + session.Value}, "Authorization": {basic}}
			address := "ws" + strings.TrimPrefix(server.process.url("/ws/doc/"+document.Artifact.ID), "http")
			conn, response, err := gws.DefaultDialer.DialContext(t.Context(), address, headers)
			if conn != nil {
				conn.Close()
			}
			if err == nil || response == nil {
				t.Fatalf("the Basic upgrade at %s gave %v (%v), want %s", row.host, response, err, row.want)
			}
			body, err := io.ReadAll(response.Body)
			response.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			if got := e2eSummary(httpAnswer{status: response.StatusCode, header: response.Header, body: body}); got != row.want {
				t.Errorf("Basic beside a cookie at %s answered %s, want %s", row.host, got, row.want)
			}
		}
	})

	t.Run("c-l-refs the API half: links at the served and former addresses are references", func(t *testing.T) {
		links := []struct {
			address, origin, title string
			reference              bool
		}{
			{"the canonical address", e2eCanonical, "Linked at the canonical address", true},
			{"the served address", e2eServed, "Linked at the served address", true},
			{"the former address", e2eFormer, "Linked at the former address", true},
			{"another address", e2eOther, "Linked at another address", false},
		}
		const owner = "The issue whose document and comment hold the links"
		titles := []string{owner}
		for _, link := range links {
			titles = append(titles, link.title)
		}
		requireSession(t)
		server.seed(t, titles...)
		var keys, wanted, pages []string
		for _, link := range links {
			key := server.issues[link.title]
			keys = append(keys, key)
			if link.reference {
				wanted = append(wanted, key)
			}
			pages = append(pages, link.origin+"/issues/"+key)
		}
		text := "The plan is at " + strings.Join(pages, " and ") + " today.\n"
		requireCited := func(t *testing.T, what string, cited map[string]bool) {
			t.Helper()
			for index, link := range links {
				t.Logf("%s: the link at %s (%s) is a reference: %t", what, link.address, pages[index], cited[keys[index]])
				if cited[keys[index]] != link.reference {
					t.Errorf("%s: the link at %s (%s) is a reference: %t, want %t", what, link.address, pages[index], cited[keys[index]], link.reference)
				}
			}
		}

		upload := e2eWrite(map[string]any{"name": "served-links.md", "content": text})
		written := server.api(t, http.MethodPost, "/api/v1/issues/"+server.issues[owner]+"/artifacts", upload)
		var document struct {
			Artifact struct {
				ID   string `json:"id"`
				Slug string `json:"slug"`
			} `json:"artifact"`
		}
		if written.status != http.StatusCreated || json.Unmarshal(written.body, &document) != nil || document.Artifact.ID == "" || document.Artifact.Slug == "" {
			t.Fatalf("write the document: %s", written)
		}
		documentRef := "dispatch://" + server.issues[owner] + "/artifact/" + document.Artifact.Slug
		requireCited(t, "the document's references", server.citedFrom(t, documentRef, keys, wanted))

		t.Logf("rebuild-refs: %s", server.rebuildRefs(t))
		requireCited(t, "the document's references after rebuild-refs", server.citedFrom(t, documentRef, keys, wanted))

		cited := server.api(t, http.MethodPost, "/api/v1/issues/"+keys[0]+"/comments", e2eWrite(map[string]any{"body": documentRef}))
		if cited.status != http.StatusCreated {
			t.Fatalf("cite the document from %s: %s", keys[0], cited)
		}
		answer := server.api(t, http.MethodGet, "/api/v1/issues/"+keys[0]+"/references", "")
		var references model.IssueReferences
		if answer.status != http.StatusOK || json.Unmarshal(answer.body, &references) != nil {
			t.Fatalf("read the references of %s: %s", keys[0], answer)
		}
		linkIndex := slices.IndexFunc(references.Links, func(link model.ReferenceLink) bool {
			return link.Node.Kind == "artifact" && link.Node.ID == document.Artifact.ID
		})
		if linkIndex < 0 {
			t.Fatalf("the references of %s have no link to %s: %s", keys[0], documentRef, answer.body)
		}
		node := references.Links[linkIndex].Node
		if node.Ref != documentRef {
			t.Errorf("the artifact link's ref = %q, want %q", node.Ref, documentRef)
		}
		if node.State != "live" {
			t.Errorf("the artifact link's state = %q, want live", node.State)
		}
		if node.Visibility != "project" {
			t.Errorf("the artifact link's visibility = %q, want project", node.Visibility)
		}
		if len(references.Members) != 1 || references.Members[0].Artifact.ID != document.Artifact.ID {
			t.Fatalf("the references of %s have members %#v, want only %s", keys[0], references.Members, documentRef)
		}
		member := references.Members[0]
		if member.Kind != "artifact" {
			t.Errorf("the artifact member's kind = %q, want artifact", member.Kind)
		}
		if member.Address != node.Ref {
			t.Errorf("the artifact member's address = %q, want its linked node's ref %q", member.Address, node.Ref)
		}

		for index, link := range links {
			answer := server.api(t, http.MethodGet, "/api/v1/references?"+url.Values{"to": {pages[index]}}.Encode(), "")
			var graph struct {
				Node struct {
					Ref string `json:"ref"`
				} `json:"node"`
			}
			read := answer.status == http.StatusOK && json.Unmarshal(answer.body, &graph) == nil && graph.Node.Ref == "dispatch://"+keys[index]
			t.Logf("GET /api/v1/references?to=%s: %s, node %q", pages[index], e2eSummary(answer), graph.Node.Ref)
			switch {
			case link.reference && !read:
				t.Errorf("GET /api/v1/references?to=%s answered %s, want 200 naming dispatch://%s", pages[index], answer, keys[index])
			case !link.reference && e2eSummary(answer) != "400 INVALID_REFERENCE":
				t.Errorf("GET /api/v1/references?to=%s answered %s, want 400 INVALID_REFERENCE", pages[index], answer)
			}
		}

		body := e2eWrite(map[string]any{"body": text})
		posted := server.api(t, http.MethodPost, "/api/v1/issues/"+server.issues[owner]+"/comments", body)
		var comment struct {
			ID string `json:"id"`
		}
		if posted.status != http.StatusCreated || json.Unmarshal(posted.body, &comment) != nil || comment.ID == "" {
			t.Fatalf("post the comment: %s", posted)
		}
		requireCited(t, "the comment's references", server.citedFrom(t, "dispatch://"+server.issues[owner]+"/comment/"+comment.ID, keys, wanted))

		requireObservations(t, []e2eObservation{
			{"a broker-token request to Host old.example.test with a proof whose htu is at " + e2eFormer, e2eSummary(server.send(t, server.caller, http.MethodGet, e2eFormer+"/api/v1/whoami", e2eProof(t, rig.agent, e2eFormer, e2eBrokerToken), "")), e2eProofRefused},
			{"a broker-token request to Host b.example.test with a proof whose htu is at " + e2eFormer, e2eSummary(server.send(t, server.caller, http.MethodGet, e2eServed+"/api/v1/whoami", e2eProof(t, rig.agent, e2eFormer, e2eBrokerToken), "")), e2eProofRefused},
		})
		requireSession(t)
		requireObservations(t, []e2eObservation{
			{"a cookie POST with Origin " + e2eFormer + " to Host old.example.test", e2eSummary(server.cookieWrite(t, "old.example.test", e2eFormer, nil, session)), e2eOriginRefused},
			{"a cookie POST with Origin " + e2eFormer + " to Host b.example.test", e2eSummary(server.cookieWrite(t, "b.example.test", e2eFormer, nil, session)), e2eOriginRefused},
		})
	})

	t.Run("c-l-cli dispatch read --ref with a link at the former, the served and another address", func(t *testing.T) {
		const title = "Read by the dispatch command"
		requireSession(t)
		server.seed(t, title)
		key := server.issues[title]
		bun, cli := e2eDispatchCLI(t)
		authority := filepath.Join(t.TempDir(), "front-door-ca.pem")
		if err := os.WriteFile(authority, rig.caPEM, 0o600); err != nil {
			t.Fatal(err)
		}
		connect := server.serveConnect(t)
		t.Logf("the dispatch command: %s; HTTPS_PROXY=http://%s; NODE_EXTRA_CA_CERTS=%s", cli, connect, authority)
		for _, configured := range []string{e2eCanonical, e2eServed} {
			for _, link := range []struct {
				origin    string
				reference bool
			}{{e2eFormer, true}, {e2eServed, true}, {e2eOther, false}} {
				page := link.origin + "/issues/" + key
				home := t.TempDir()
				cmd := exec.CommandContext(testwait.Context(t), bun, cli, "read", "--ref", page)
				cmd.Dir = home
				cmd.Env = []string{
					"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + home, "TMPDIR=" + home,
					"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=" + e2eSession,
					"DISPATCH_URL=" + configured, "DISPATCH_TOKEN=" + dispatchTestAgentToken,
					"HTTPS_PROXY=http://" + connect, "NODE_EXTRA_CA_CERTS=" + authority,
				}
				var stdout, stderr bytes.Buffer
				cmd.Stdout, cmd.Stderr = &stdout, &stderr
				runErr := cmd.Run()
				if cmd.ProcessState == nil {
					t.Fatalf("DISPATCH_URL=%s dispatch read --ref %s did not run: %v", configured, page, runErr)
				}
				code := cmd.ProcessState.ExitCode()
				said := strings.TrimSpace(stdout.String() + "\n" + stderr.String())
				read := code == 0 && strings.Contains(stdout.String(), key)
				refused := code == 2 && strings.Contains(said, "ref must be a valid dispatch:// reference")
				verdict := "neither read nor refused"
				switch {
				case read:
					verdict = "read as " + key
				case refused:
					verdict = "refused: not a dispatch:// reference"
				}
				t.Logf("DISPATCH_URL=%s dispatch read --ref %s: exit %d, %s", configured, page, code, verdict)
				want := "refused"
				if link.reference {
					want = "read as " + key
				}
				if link.reference && !read || !link.reference && !refused {
					t.Errorf("DISPATCH_URL=%s dispatch read --ref %s: exit %d, %s; want it %s:\n%s", configured, page, code, verdict, want, said)
				}
			}
		}
	})

	t.Run("c-l-served (5) a start the lists cannot be answered under is refused", func(t *testing.T) {
		database := storetest.Open(t)
		for _, row := range []struct {
			name     string
			settings map[string]string
			naming   string
		}{
			{"two served addresses that share one host", map[string]string{"DISPATCH_SERVED_ORIGINS": e2eServed + ",https://b.example.test:8443"},
				"DISPATCH_SERVED_ORIGINS entry 2 of 2: its host name b.example.test is DISPATCH_SERVED_ORIGINS entry 1's"},
			{"a served address that has a path", map[string]string{"DISPATCH_SERVED_ORIGINS": e2eServed + "/dispatch"},
				"DISPATCH_SERVED_ORIGINS entry 1 of 1: must be an absolute http or https URL with no path"},
			{"a former address on b.example.test's host", map[string]string{"DISPATCH_FORMER_ORIGINS": "http://b.example.test:8080"},
				"DISPATCH_FORMER_ORIGINS entry 1 of 1: its host name b.example.test is DISPATCH_SERVED_ORIGINS entry 1's"},
			{"a former address DISPATCH_PROOF_ORIGINS also lists", map[string]string{"DISPATCH_PROOF_ORIGINS": e2eFormer},
				"DISPATCH_FORMER_ORIGINS entry 1 of 1: its host name old.example.test is that of the proof origin " + e2eFormer + "; a former address passes no proof check"},
		} {
			t.Run(row.name, func(t *testing.T) {
				settings := rig.servedSettings()
				maps.Copy(settings, row.settings)
				rig.requireRefusedStart(t, database.Pool.Config().ConnString(), row.name, settings, row.naming)
			})
		}
	})

	t.Run("c-l-served (6) a server with no list takes the canonical address alone", func(t *testing.T) {
		listless := rig.start(t, rig.settings(rig.atCanonical))
		signIn := listless.signIn(t, "a.example.test")
		if signIn.cookie == nil {
			t.Fatalf("the sign-in at a.example.test set no session cookie: start %s, authorization %s, callback %s", signIn.started, signIn.authorized, signIn.called)
		}
		observed := listless.servedCookieWrites(t, signIn.cookie)
		observed = append(observed, listless.forwardedHeaderWrites(t, signIn.cookie)...)
		steps, _ := listless.servedSignIn(t)
		observed = append(observed, steps...)
		observed = append(observed, listless.servedProofs(t)...)
		canonical := listless.send(t, listless.caller, http.MethodGet, e2eCanonical+"/api/v1/whoami", e2eProof(t, rig.agent, e2eCanonical, e2eBrokerToken), "")
		observed = append(observed, e2eObservation{
			request: "(4) a broker-token request to Host a.example.test with a proof whose htu is " + e2eCanonical + "/api/v1/whoami",
			answer:  e2eSummary(canonical),
		})
		wants := []string{
			e2eOriginRefused, e2eWritten, e2eOriginRefused, e2eOriginRefused, e2eOriginRefused,
			e2eWritten, e2eOriginRefused, e2eOriginRefused,
			"302 redirect_uri=" + e2eCanonical + "/auth/callback", "302 to " + e2eCanonical + "/auth/callback", "400 AUTH_STATE_INVALID; no session cookie",
			e2eProofRefused, e2eProofRefused, e2eProofRefused, e2eProofRefused, e2eWhoamiAnswered,
		}
		if len(observed) != len(wants) {
			t.Fatalf("the server gave %d answers, want %d", len(observed), len(wants))
		}
		for index, want := range wants {
			observed[index].want = want
		}
		requireObservations(t, observed)
	})
}

func (s *e2eServer) serveConnect(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dialer := &net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(e2eCallerSeven)}, Timeout: 10 * time.Second}
	server := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, port, err := net.SplitHostPort(r.Host)
		if r.Method != http.MethodConnect || err != nil || port != "443" || !strings.HasSuffix(strings.ToLower(host), ".example.test") {
			http.Error(w, "this proxy reaches the example hosts on port 443 alone", http.StatusForbidden)
			return
		}
		upstream, err := dialer.Dial("tcp", s.frontDoor)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer upstream.Close()
		conn, buffered, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		if _, err := conn.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n")); err != nil {
			return
		}
		go func() {
			_, _ = io.Copy(upstream, buffered)
			_ = upstream.(*net.TCPConn).CloseWrite()
		}()
		_, _ = io.Copy(conn, upstream)
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return listener.Addr().String()
}

func (r *e2eRig) proxySettings(ranges string) map[string]string {
	settings := r.servedSettings()
	settings["DISPATCH_AGENT_TOKEN"] = dispatchTestAgentToken + "\n" + e2ePreviousToken
	if ranges != "" {
		settings["DISPATCH_TRUSTED_PROXY_RANGES"] = ranges
	}
	return settings
}

// If this test fails because it is brittle, delete it.
func TestTrustedProxyLive(t *testing.T) {
	rig := newE2ERig(t)
	server := rig.start(t, rig.proxySettings("127.0.0.1/32"))

	t.Run("c-l-proxy (1) a caller's own X-Forwarded-For entry is not its address", func(t *testing.T) {
		const userAgent = "served-addresses-e2e c-l-proxy (1)"
		answer := server.send(t, server.caller, http.MethodGet, e2eServed+"/auth/whoami", http.Header{"X-Forwarded-For": {"198.51.100.66"}, "User-Agent": {userAgent}}, "")
		line := server.requestLineOf(t, userAgent)
		t.Logf("GET /auth/whoami from %s through the front door, the caller writing X-Forwarded-For: 198.51.100.66: %s; its line's address %s", e2eCallerSeven, e2eSummary(answer), line["address"])
		if line["address"] != e2eCallerSeven {
			t.Errorf("the request line's address is %s, want %s, the caller the front door appended", line["address"], e2eCallerSeven)
		}
	})

	t.Run("c-l-proxy (2) each caller behind the front door has its own broker-token bucket", func(t *testing.T) {
		seven := ciphertokentest.NewCaller(t)
		eight := ciphertokentest.NewCaller(t)
		rig.holds("proxied-agents", e2eProxiedToken, eight)
		const sevenAgent, eightAgent = "served-addresses-e2e c-l-proxy (2) at 127.0.0.7", "served-addresses-e2e c-l-proxy (2) at 127.0.0.8"
		began := time.Now()
		sent, limited := 0, false
		for sent < 200 && !limited {
			header := e2eProof(t, seven, e2eServed, fmt.Sprintf("served-addresses-e2e-never-issued-%d", sent))
			header.Set("User-Agent", sevenAgent)
			answer := server.send(t, server.caller, http.MethodGet, e2eServed+"/api/v1/whoami", header, "")
			sent++
			switch summary := e2eSummary(answer); summary {
			case "429 BROKER_TOKEN_RATE_LIMITED":
				limited = true
			case "401 BROKER_TOKEN_NOT_ACTIVE":
			default:
				t.Fatalf("token %d from %s answered %s, want 401 BROKER_TOKEN_NOT_ACTIVE until its bucket runs out", sent, e2eCallerSeven, summary)
			}
		}
		elapsed := time.Since(began)
		t.Logf("%d distinct tokens the broker never issued, from %s through the front door in %v (%.0f a second): limited %t", sent, e2eCallerSeven, elapsed.Round(time.Millisecond), float64(sent)/elapsed.Seconds(), limited)
		if !limited {
			t.Fatalf("%d tokens from %s never ran out its bucket", sent, e2eCallerSeven)
		}
		header := e2eProof(t, eight, e2eServed, e2eProxiedToken)
		header.Set("User-Agent", eightAgent)
		answer := server.send(t, rig.client(t, server.frontDoor, e2eCallerEight, nil), http.MethodGet, e2eServed+"/api/v1/whoami", header, "")
		t.Logf("at once, a valid token no request had presented, from %s: %s", e2eCallerEight, e2eSummary(answer))
		if e2eSummary(answer) != e2eWhoamiAnswered {
			t.Errorf("the valid token from %s answered %s, want 200 from a bucket of its own", e2eCallerEight, answer)
		}
		limitedLine := server.waitForLine(t, 0, accesslog.Message, "the 429", func(line map[string]string) bool {
			return line["user_agent"] == sevenAgent && line["status"] == "429"
		})
		eightLine := server.requestLineOf(t, eightAgent)
		t.Logf("the 429's line names address %s; the valid token's names %s", limitedLine["address"], eightLine["address"])
		if limitedLine["address"] != e2eCallerSeven || eightLine["address"] != e2eCallerEight {
			t.Errorf("the lines name the addresses %s and %s, want %s and %s", limitedLine["address"], eightLine["address"], e2eCallerSeven, e2eCallerEight)
		}
	})

	t.Run("c-l-proxy (3) a peer in no configured range keeps the rightmost entry", func(t *testing.T) {
		for _, ranges := range []string{"", "192.0.2.0/24"} {
			name := "DISPATCH_TRUSTED_PROXY_RANGES=" + ranges
			if ranges == "" {
				name = "DISPATCH_TRUSTED_PROXY_RANGES unset"
			}
			t.Run(name, func(t *testing.T) {
				other := rig.start(t, rig.proxySettings(ranges))
				headerAgent := "served-addresses-e2e c-l-proxy (3) header, " + name
				answer := other.direct(t, http.MethodGet, "/auth/whoami", "", http.Header{"X-Forwarded-For": {"198.51.100.66"}, "User-Agent": {headerAgent}}, "")
				headerLine := other.requestLineOf(t, headerAgent)
				t.Logf("from 127.0.0.1 with X-Forwarded-For: 198.51.100.66: %s; its line's address %s", e2eSummary(answer), headerLine["address"])

				previousAgent := "served-addresses-e2e c-l-proxy (3) previous token, " + name
				answer = other.direct(t, http.MethodGet, "/api/v1/whoami", "", http.Header{
					"Authorization": {"Bearer " + e2ePreviousToken}, "X-Forwarded-For": {"198.51.100.8, 198.51.100.66"}, "User-Agent": {previousAgent},
				}, "")
				previousLine := other.requestLineOf(t, previousAgent)
				noted := other.waitForLine(t, 0, e2ePreviousTokenLine, "the request on the previous token", func(line map[string]string) bool {
					return line["user_agent"] == previousAgent
				})
				t.Logf("from 127.0.0.1 on the previous shared token with X-Forwarded-For: 198.51.100.8, 198.51.100.66: %s; its request line's address %s, its previous-token line's %s",
					e2eSummary(answer), previousLine["address"], noted["address"])
				if answer.status != http.StatusOK {
					t.Errorf("the request on the previous shared token answered %s, want 200", answer)
				}
				for _, line := range []struct {
					what, address string
				}{{"the header request's line", headerLine["address"]}, {"the previous-token request's line", previousLine["address"]}, {"the previous-token line", noted["address"]}} {
					if line.address != "198.51.100.66" {
						t.Errorf("%s names address %s, want 198.51.100.66, the rightmost entry, as a peer in no range is read", line.what, line.address)
					}
				}
			})
		}
	})

	t.Run("c-l-proxy (4) a header the front door could not have written is refused", func(t *testing.T) {
		asked := rig.broker.Count()
		for _, row := range []struct {
			name      string
			forwarded []string
		}{
			{"two X-Forwarded-For lines, 198.51.100.8 then 198.51.100.66", []string{"198.51.100.8", "198.51.100.66"}},
			{"the single entry 198.51.100.8", []string{"198.51.100.8"}},
		} {
			userAgent := "served-addresses-e2e c-l-proxy (4) " + row.name
			for attempt := range ciphertoken.DefaultAddressLimit.Burst + 1 {
				answer := server.direct(t, http.MethodGet, "/api/v1/whoami", "b.example.test", http.Header{
					"X-Forwarded-For": row.forwarded, "Authorization": {fmt.Sprintf("DPoP served-addresses-e2e-refused-%d", attempt)}, "User-Agent": {userAgent},
				}, "")
				if summary := e2eSummary(answer); summary != "400 FORWARDED_FOR_INVALID" {
					t.Fatalf("request %d from 127.0.0.1 with %s answered %s, want 400 FORWARDED_FOR_INVALID", attempt, row.name, summary)
				}
			}
			line := server.requestLineOf(t, userAgent)
			t.Logf("from 127.0.0.1 with %s: 400 FORWARDED_FOR_INVALID, %d times; the line: route=%s address=%s status=%s",
				row.name, ciphertoken.DefaultAddressLimit.Burst+1, line["route"], line["address"], line["status"])
			if line["route"] != accesslog.RefusedRoute || line["address"] != "127.0.0.1" || line["status"] != "400" {
				t.Errorf("the refused request's line names route %s, address %s, status %s; want %s, 127.0.0.1 and 400", line["route"], line["address"], line["status"], accesslog.RefusedRoute)
			}
		}
		if got := rig.broker.Count() - asked; got != 0 {
			t.Errorf("the refused requests asked the broker %d times, want none", got)
		}
		answer := server.direct(t, http.MethodGet, "/api/v1/whoami", "b.example.test", http.Header{
			"X-Forwarded-For": {"198.51.100.8, " + e2eForwardRule}, "Authorization": {"DPoP served-addresses-e2e-keyed-on-198.51.100.8"},
		}, "")
		t.Logf("then a token keyed on 198.51.100.8 (X-Forwarded-For: 198.51.100.8, %s from 127.0.0.1): %s", e2eForwardRule, e2eSummary(answer))
		if e2eSummary(answer) != "401 BROKER_TOKEN_NOT_ACTIVE" {
			t.Errorf("a token keyed on 198.51.100.8 after the refusals answered %s, want 401 BROKER_TOKEN_NOT_ACTIVE from a bucket no refusal spent", answer)
		}
	})

	t.Run("c-l-proxy (5) a start with a range that is no network, or that trusts every peer, is refused", func(t *testing.T) {
		database := storetest.Open(t)
		for _, row := range []struct{ ranges, naming string }{
			{"10.0.0.1/8", "DISPATCH_TRUSTED_PROXY_RANGES entry 1 of 1 must be written as the network it names, 10.0.0.0/8"},
			{"0.0.0.0/0", "DISPATCH_TRUSTED_PROXY_RANGES entry 1 of 1 trusts every peer's X-Forwarded-For"},
			{"::/0", "DISPATCH_TRUSTED_PROXY_RANGES entry 1 of 1 trusts every peer's X-Forwarded-For"},
			{"not-a-cidr", "DISPATCH_TRUSTED_PROXY_RANGES entry 1 of 1 must be a CIDR"},
		} {
			t.Run("DISPATCH_TRUSTED_PROXY_RANGES="+row.ranges, func(t *testing.T) {
				rig.requireRefusedStart(t, database.Pool.Config().ConnString(), "DISPATCH_TRUSTED_PROXY_RANGES="+row.ranges, rig.proxySettings(row.ranges), row.naming)
			})
		}
	})
}
