package main

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/credentialform"
	"github.com/sjawhar/envoy/internal/credentialform/credentialformtest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestTheListenerBinaryRefusesAnAccountListThatNamesNoAccount(t *testing.T) {
	t.Parallel()
	issuer := oidctest.New(t)
	binary := cmdtest.Build(t, "envoy-listener")
	uri := testnats.URL(t)
	for _, value := range []string{"   ", ", ,"} {
		cmd := exec.CommandContext(testwait.Context(t), binary)
		cmd.Env = []string{
			"PORT=0", "ENVOY_LISTEN_HOST=127.0.0.1", "ENVOY_MACHINE_ID=oidc-accounts-blank", "NATS_URLS=" + uri,
			"ENVOY_OIDC_ISSUER=" + issuer.URL(), "ENVOY_OIDC_AUDIENCE=" + listenerTestAudience, "ENVOY_OIDC_ACCOUNTS=" + value,
		}
		output, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(output), "ENVOY_OIDC_ACCOUNTS is set but names no account") {
			t.Fatalf("ENVOY_OIDC_ACCOUNTS=%q: the start ended with %v, want exit 1 naming the setting:\n%s", value, err, output)
		}
	}
	listener := startListenerProcess(t, binary, uri, "oidc-accounts-empty",
		"ENVOY_OIDC_ISSUER="+issuer.URL(), "ENVOY_OIDC_AUDIENCE="+listenerTestAudience, "ENVOY_OIDC_ACCOUNTS=")
	listener.waitHealthy(t)
}

func TestTheListenerBinaryMasksACredentialInItsStandardLog(t *testing.T) {
	t.Parallel()
	planted := credentialformtest.Planteds(t)[0].Text
	for _, args := range [][]string{nil, {raiseHolderEpochsCommand}} {
		cmd := exec.CommandContext(testwait.Context(t), cmdtest.Build(t, "envoy-listener"), args...)
		cmd.Env = []string{"ENVOY_MACHINE_ID=masked-log", "NATS_URLS=nats://127.0.0.1:1", config.SourceCheckEnvVar + "=" + planted}
		output, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			t.Fatalf("envoy-listener %v ended with %v, want exit 1:\n%s", args, err, output)
		}
		refusal := "invalid " + config.SourceCheckEnvVar + " " + strconv.Quote(credentialform.Mark) + ": want true, false, or unset\n"
		if !strings.Contains(string(output), refusal) || strings.Contains(string(output), planted) {
			t.Errorf("envoy-listener %v refuses its setting with %q, want %q and nowhere the credential the setting holds", args, output, refusal)
		}
	}
}

func TestTheListenerBinaryHoldsProjectedTokensToItsListAndCountsThem(t *testing.T) {
	t.Parallel()
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "listener-process-key")
	listed := issuer.Mint(t, key, issuer.Claims(listenerListedSubject, listenerTestAudience))
	unlisted := issuer.Mint(t, key, issuer.Claims(listenerUnlistedSubject, listenerTestAudience))
	binary := armedListenerBinary(t)
	uri := testnats.URL(t)
	pair := []string{"ENVOY_OIDC_ISSUER=" + issuer.URL(), "ENVOY_OIDC_AUDIENCE=" + listenerTestAudience}

	for _, tc := range []struct {
		name, machineID string
		env             []string
		wantUnlisted    int
		wantOIDC        int
	}{
		{name: "held to ENVOY_OIDC_ACCOUNTS", machineID: "oidc-accounts-held", env: append([]string{"ENVOY_OIDC_ACCOUNTS=" + listenerListedSubject}, pair...),
			wantUnlisted: http.StatusUnauthorized, wantOIDC: 1},
		{name: "held to a list written with commas", machineID: "oidc-accounts-commas",
			env:          append([]string{"ENVOY_OIDC_ACCOUNTS=" + listenerListedSubject + ", system:serviceaccount:example:other"}, pair...),
			wantUnlisted: http.StatusUnauthorized, wantOIDC: 1},
		{name: "with no list, as before", machineID: "oidc-accounts-unset", env: pair,
			wantUnlisted: http.StatusOK, wantOIDC: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener := startListenerProcess(t, binary, uri, tc.machineID, tc.env...)
			listener.waitHealthy(t)
			base := "http://127.0.0.1:" + strconv.Itoa(listener.port)
			call := func(bearer string) int {
				t.Helper()
				request := mustRequest(t, http.MethodGet, base+"/v1/sessions").WithContext(testwait.Context(t))
				request.Header.Set("Authorization", "Bearer "+bearer)
				status, _ := do(t, request)
				return status
			}

			if status := call(listed); status != http.StatusOK {
				t.Fatalf("the listed subject's token: status %d, want 200\n%s", status, listener.Output.String())
			}
			if status := call(unlisted); status != tc.wantUnlisted {
				t.Fatalf("the unlisted subject's token: status %d, want %d\n%s", status, tc.wantUnlisted, listener.Output.String())
			}
			if status := call(listenerTestToken); status != http.StatusOK {
				t.Fatalf("the shared token: status %d, want 200", status)
			}

			_, metrics := do(t, mustRequest(t, http.MethodGet, base+"/metrics"))
			for _, want := range []string{
				`envoy_listener_requests_total{credential="oidc",path="/v1/sessions"} ` + strconv.Itoa(tc.wantOIDC),
				`envoy_listener_requests_total{credential="shared_token",path="/v1/sessions"} 1`,
			} {
				if !strings.Contains(metrics, want+"\n") {
					t.Fatalf("/metrics does not carry %s:\n%s", want, metrics)
				}
			}
		})
	}
}

func TestTheListenerBinaryTakesItsRolesFromTheRoleFrontUnderEnforce(t *testing.T) {
	t.Parallel()
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "listener-role-front-key")
	subject := issuer.Mint(t, key, issuer.Claims(listenerUnlistedSubject, listenerTestAudience))
	binary := cmdtest.Build(t, "envoy-listener")
	uri := testnats.URL(t)
	listener := startListenerProcess(t, binary, uri, "role-front-enforce",
		"ENVOY_OIDC_ISSUER="+issuer.URL(), "ENVOY_OIDC_AUDIENCE="+listenerTestAudience,
		"ENVOY_ROLE_FRONT=enforce", "ENVOY_ROLE_GROUP=access-listener-{role}@example.com", "ENVOY_ROLE_PRINCIPAL_PREFIX=wp-")
	listener.waitHealthy(t)
	listener.WaitForOutput(t, "ENVOY_ROLE_FRONT=enforce")
	base := "http://127.0.0.1:" + strconv.Itoa(listener.port)
	call := func(path, bearer string, roles ...string) int {
		t.Helper()
		request := mustRequest(t, http.MethodGet, base+path).WithContext(testwait.Context(t))
		request.Header.Set("Authorization", "Bearer "+bearer)
		for _, role := range roles {
			request.Header.Add("X-Theorem-Roles", role)
		}
		status, _ := do(t, request)
		return status
	}

	if status := call("/v1/sessions", subject, "access-listener-alerts@example.com"); status != http.StatusOK {
		t.Fatalf("a subject no list names, beside a header with a role of the listener: status %d, want 200\n%s", status, listener.Output.String())
	}
	if status := call("/v1/sessions", subject); status != http.StatusForbidden {
		t.Fatalf("the same subject without the header: status %d, want 403\n%s", status, listener.Output.String())
	}
	if status := call("/v1/sessions", listenerTestToken); status != http.StatusOK {
		t.Fatalf("the shared token without the header: status %d, want 200", status)
	}
	const unknown = "/v1/registry/unknown?view=live-move-registration"
	if status := call(unknown, subject, "access-listener-dispatch@example.com"); status != http.StatusNotFound {
		t.Fatalf("the live move registration of an unknown session, read by a caller the front gives the role of Dispatch: status %d, want 404\n%s", status, listener.Output.String())
	}
	if status := call(unknown, subject, "access-listener-alerts@example.com"); status != http.StatusForbidden {
		t.Fatalf("the same read by a caller with another role: status %d, want 403\n%s", status, listener.Output.String())
	}
}

func TestTheListenerBinaryAdmitsDispatchsMintedGoogleTokenUnderEnforce(t *testing.T) {
	t.Parallel()
	const account = "dispatch-cipher@example-project.iam.gserviceaccount.com"
	google := startGoogleIssuerStandIn(t)
	google.answer()
	projected := oidctest.New(t)
	projectedToken := projected.Mint(t, projected.PublishKey(t, "cluster-key"), projected.Claims("system:serviceaccount:dispatch:example-dispatch", listenerGoogleAudience))
	listener := startListenerProcess(t, cmdtest.Build(t, "envoy-listener"), testnats.URL(t), "role-front-minted-dispatch", append(google.env(),
		"ENVOY_OIDC_GOOGLE_AUDIENCE="+listenerGoogleAudience, "ENVOY_OIDC_GOOGLE_ACCOUNTS="+account, "ENVOY_DISPATCH_PRINCIPAL="+account,
		"ENVOY_ROLE_FRONT=enforce", "ENVOY_ROLE_GROUP=access-listener-{role}@example.com", "ENVOY_ROLE_PRINCIPAL_PREFIX=wp-")...)
	listener.waitHealthy(t)
	const dispatchRead = "/v1/registry/unknown?view=live-move-registration"
	call := func(bearer string) int {
		t.Helper()
		request := mustRequest(t, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(listener.port)+dispatchRead).WithContext(testwait.Context(t))
		request.Header.Set("Authorization", "Bearer "+bearer)
		request.Header.Set("X-Theorem-Roles", "access-listener-dispatch@example.com")
		status, _ := do(t, request)
		return status
	}
	if status := call(google.tokenFor(t, account, listenerGoogleAudience)); status != http.StatusNotFound {
		t.Fatalf("Dispatch's minted token for the front's audience, with the role of Dispatch: status %d, want 404 (admitted as Dispatch)\n%s", status, listener.Output.String())
	}
	if status := call(google.tokenFor(t, account, "https://another-listener.example")); status != http.StatusUnauthorized {
		t.Fatalf("the same account's token for another audience: status %d, want 401\n%s", status, listener.Output.String())
	}
	if status := call(projectedToken); status != http.StatusUnauthorized {
		t.Fatalf("Dispatch's projected Kubernetes token: status %d, want 401\n%s", status, listener.Output.String())
	}
}

func TestTheListenerBinaryChecksItsAccountSettingsByTheModeOfItsRoleFront(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-listener")
	uri := testnats.URL(t)
	google := startGoogleIssuerStandIn(t)
	audience := "ENVOY_OIDC_GOOGLE_AUDIENCE=" + listenerGoogleAudience
	for _, tc := range []struct {
		name, machineID, want string
		env                   []string
	}{
		{name: "off, a Google audience with no account list", machineID: "role-front-off-audience", want: "ENVOY_OIDC_GOOGLE_ACCOUNTS",
			env: []string{audience}},
		{name: "enforce with no group form", machineID: "role-front-no-group", want: "ENVOY_ROLE_GROUP",
			env: []string{"ENVOY_ROLE_FRONT=enforce", "ENVOY_ROLE_PRINCIPAL_PREFIX=wp-"}},
		{name: "enforce with no principal prefix", machineID: "role-front-no-prefix", want: "ENVOY_ROLE_PRINCIPAL_PREFIX",
			env: []string{"ENVOY_ROLE_FRONT=enforce", "ENVOY_ROLE_GROUP=access-listener-{role}@example.com"}},
		{name: "a mode that is neither off nor enforce", machineID: "role-front-on", want: "ENVOY_ROLE_FRONT",
			env: []string{"ENVOY_ROLE_FRONT=on", "ENVOY_ROLE_GROUP=access-listener-{role}@example.com", "ENVOY_ROLE_PRINCIPAL_PREFIX=wp-"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(testwait.Context(t), binary)
			cmd.Env = append(append([]string{"PORT=0", "ENVOY_LISTEN_HOST=127.0.0.1", "ENVOY_MACHINE_ID=" + tc.machineID, "NATS_URLS=" + uri}, google.env()...), tc.env...)
			output, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(output), tc.want) {
				t.Fatalf("%v: the start ended with %v, want exit 1 naming %s:\n%s", tc.env, err, tc.want, output)
			}
		})
	}
	cluster := oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "listener-role-front-key")
	listener := startListenerProcess(t, binary, uri, "role-front-enforce-audience",
		append(google.env(), audience, "ENVOY_OIDC_ISSUER="+cluster.URL(), "ENVOY_OIDC_AUDIENCE="+listenerTestAudience,
			"ENVOY_ROLE_FRONT=enforce", "ENVOY_ROLE_GROUP=access-listener-{role}@example.com", "ENVOY_ROLE_PRINCIPAL_PREFIX=wp-",
			"ENVOY_DISPATCH_PRINCIPAL="+listenerGoogleOtherEmail)...)
	listener.waitHealthy(t)
	base := "http://127.0.0.1:" + strconv.Itoa(listener.port)
	call := func(bearer string) int {
		t.Helper()
		request := mustRequest(t, http.MethodGet, base+"/v1/sessions").WithContext(testwait.Context(t))
		request.Header.Set("Authorization", "Bearer "+bearer)
		request.Header.Set("X-Theorem-Roles", "access-listener-alerts@example.com")
		status, _ := do(t, request)
		return status
	}
	google.answer()
	other := google.token(t, listenerGoogleOtherEmail)
	waitFor(t, "a Google identity token of another service account, beside a header with a role of the listener, to be admitted once Google's issuer answers", func() bool {
		return call(other) == http.StatusOK
	})
	if status := call(google.token(t, listenerWorkloadAccount)); status != http.StatusUnauthorized {
		t.Fatalf("a Google identity token of a workload principal beside a header with a role of the listener: status %d, want 401\n%s", status, listener.Output.String())
	}
	listener.WaitForOutput(t, `"reason":"workload_principal"`)
	if status := call(cluster.Mint(t, clusterKey, cluster.Claims(listenerUnlistedSubject, listenerTestAudience))); status != http.StatusOK {
		t.Fatalf("the same workload's projected token beside a header with a role of the listener: status %d, want 200\n%s", status, listener.Output.String())
	}
}

// A listener that takes Google identities whose issuer does not answer discovery at start comes up
// ready and serves while it tries again, as one whose cluster issuer does not
// (TestAListenerWhoseOIDCIssuerFailsAtStartServesOnceItAnswers). It logs a failed discovery that
// names Google's issuer and carries the stand-in's refusal. While the issuer does not answer,
// /healthz answers 200 with "google" false and "oidc" null, /v1 serves the shared token, and a
// listed account's Google identity token is answered 503 with Retry-After: 1, never 401. Once the
// issuer answers, a read discovers it with no restart: the Google identity token is admitted,
// "google" reads true, and the background reads log the success once. The binary is the
// production one, unchanged, so what runs is main's own wiring of Google's issuer, reaching a
// stand-in the way it would reach Google (googleIssuerStandIn).
func TestAListenerWhoseGoogleIssuerFailsAtStartServesOnceItAnswers(t *testing.T) {
	t.Parallel()
	google := startGoogleIssuerStandIn(t)
	googleToken := google.token(t, listenerGoogleAccount)
	started := time.Now()
	listener := startListenerProcess(t, cmdtest.Build(t, "envoy-listener"), testnats.URL(t), "google-issuer-start",
		append(google.env(), "ENVOY_OIDC_GOOGLE_AUDIENCE="+listenerGoogleAudience, "ENVOY_OIDC_GOOGLE_ACCOUNTS="+listenerGoogleAccount)...)
	failedReads := func() int {
		return countLines(listener.Output.String(), discoveryFailedLine, "issuer="+oidc.GoogleIssuer, googleStandInUnavailable)
	}
	if !testwait.Holds(30*time.Second, 20*time.Millisecond, func() bool {
		if failedReads() > 0 {
			return true
		}
		select {
		case <-listener.Exited:
			output := listener.Output.String()
			t.Fatalf("the listener exited while Google's discovery failed, with %s, after the stand-in failed %d discovery reads; its last line was %q:\n%s",
				listener.Cmd.ProcessState, google.failedReads(), lastOutputLine(output), output)
		default:
		}
		return false
	}) {
		t.Fatalf("the listener logged no failed discovery of %s carrying the stand-in's 503 within 30s; the stand-in failed %d discovery reads and the proxy was asked for %v:\n%s",
			oidc.GoogleIssuer, google.failedReads(), google.connects(), listener.Output.String())
	}
	listener.waitHealthy(t)

	base := "http://127.0.0.1:" + strconv.Itoa(listener.port)
	call := func(bearer string) *http.Response {
		t.Helper()
		request := mustRequest(t, http.MethodGet, base+"/v1/sessions")
		request.Header.Set("Authorization", "Bearer "+bearer)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatalf("GET /v1/sessions: %v", err)
		}
		_ = response.Body.Close()
		return response
	}
	wantGoogleHealth := func(read bool) {
		t.Helper()
		status, body := callListener(t, listener.port, http.MethodGet, "/healthz", "")
		var health listenerwire.Health
		if err := json.Unmarshal([]byte(body), &health); err != nil || status != http.StatusOK || health.Google == nil || *health.Google != read || !strings.Contains(body, `"oidc":null`) {
			t.Fatalf("/healthz = %d %s (%v), want 200 with google %t and oidc null", status, body, err, read)
		}
	}

	wantGoogleHealth(false)
	if response := call(listenerTestToken); response.StatusCode != http.StatusOK {
		t.Fatalf("/v1 with the shared token while Google's discovery fails = %d, want 200:\n%s", response.StatusCode, listener.Output.String())
	}
	if response := call(googleToken); response.StatusCode != http.StatusServiceUnavailable || response.Header.Get("Retry-After") != "1" {
		t.Fatalf("/v1 with a listed account's Google identity token while Google's discovery fails = %d (Retry-After %q), want 503 with Retry-After: 1:\n%s",
			response.StatusCode, response.Header.Get("Retry-After"), listener.Output.String())
	}

	failed := google.answer()
	waitFor(t, "a listed account's Google identity token to be admitted once Google's issuer answers", func() bool {
		return call(googleToken).StatusCode == http.StatusOK
	})
	wantGoogleHealth(true)
	discovered := func() int {
		return countLines(listener.Output.String(), "oidc: discovered the issuer", "issuer="+oidc.GoogleIssuer)
	}
	waitFor(t, "the listener to log that it discovered Google's issuer", func() bool { return discovered() > 0 })
	output := listener.Output.String()
	if succeeded := discovered(); succeeded != 1 {
		t.Fatalf("the listener logged %d successful discoveries of %s, want 1:\n%s", succeeded, oidc.GoogleIssuer, output)
	}
	if most := 1 + int(time.Since(started)/time.Minute); failedReads() > most {
		t.Fatalf("the listener logged %d failed discoveries of %s for the %d reads the stand-in failed in %s, want at most %d, one a minute:\n%s",
			failedReads(), oidc.GoogleIssuer, failed, time.Since(started).Round(time.Second), most, output)
	}
	select {
	case <-listener.Exited:
		t.Fatalf("the listener exited while it waited for Google's issuer:\n%s", listener.Output.String())
	default:
	}
}

func countLines(output string, words ...string) int {
	count := 0
	for line := range strings.SplitSeq(output, "\n") {
		holds := true
		for _, word := range words {
			holds = holds && strings.Contains(line, word)
		}
		if holds {
			count++
		}
	}
	return count
}

const (
	googleIssuerName         = "accounts.google.com"
	googleIssuerHost         = googleIssuerName + ":443"
	googleStandInUnavailable = "the stand-in for Google's issuer is not answering discovery"
)

type googleIssuerStandIn struct {
	issuer   *oidctest.Issuer
	key      *oidctest.Key
	proxyURL string
	caFile   string

	mu        sync.Mutex
	answering bool
	failed    int
	asked     []string
}

func startGoogleIssuerStandIn(t *testing.T) *googleIssuerStandIn {
	t.Helper()
	g := &googleIssuerStandIn{issuer: oidctest.New(t)}
	g.key = g.issuer.PublishKey(t, "google-signing-key")
	keys, err := url.Parse(g.issuer.URL())
	if err != nil {
		t.Fatalf("parse the key issuer's URL %q: %v", g.issuer.URL(), err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", g.serveDiscovery)
	mux.Handle("GET /keys", httputil.NewSingleHostReverseProxy(keys))
	authority, leaf := googleIssuerCertificate(t)
	g.caFile = filepath.Join(t.TempDir(), "google-issuer-authority.pem")
	if err := os.WriteFile(g.caFile, authority, 0o600); err != nil {
		t.Fatalf("write the test authority's certificate: %v", err)
	}
	server := httptest.NewUnstartedServer(mux)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{leaf}}
	server.StartTLS()
	t.Cleanup(server.Close)
	g.proxyURL = "http://" + g.startProxy(t, server.Listener.Addr().String())
	return g
}

func (g *googleIssuerStandIn) env() []string {
	return []string{"HTTPS_PROXY=" + g.proxyURL, "SSL_CERT_FILE=" + g.caFile}
}

func (g *googleIssuerStandIn) token(t *testing.T, account string) string {
	t.Helper()
	return g.tokenFor(t, account, listenerGoogleAudience)
}

func (g *googleIssuerStandIn) tokenFor(t *testing.T, account, audience string) string {
	t.Helper()
	claims := g.issuer.Claims("118000000000000000001", audience)
	claims["iss"], claims["email"], claims["email_verified"] = oidc.GoogleIssuer, account, true
	return g.issuer.Mint(t, g.key, claims)
}

func (g *googleIssuerStandIn) serveDiscovery(w http.ResponseWriter, _ *http.Request) {
	g.mu.Lock()
	answering := g.answering
	if !answering {
		g.failed++
	}
	g.mu.Unlock()
	if !answering {
		http.Error(w, googleStandInUnavailable, http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"issuer":                                oidc.GoogleIssuer,
		"jwks_uri":                              oidc.GoogleIssuer + "/keys",
		"id_token_signing_alg_values_supported": []string{"RS256"},
	})
}

func (g *googleIssuerStandIn) answer() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.answering = true
	return g.failed
}

func (g *googleIssuerStandIn) failedReads() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.failed
}

func (g *googleIssuerStandIn) connects() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.asked...)
}

func (g *googleIssuerStandIn) startProxy(t *testing.T, upstream string) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the stand-in's proxy: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go g.tunnel(client, upstream)
		}
	}()
	return listener.Addr().String()
}

func (g *googleIssuerStandIn) tunnel(client net.Conn, upstream string) {
	defer client.Close()
	buffered := bufio.NewReader(client)
	request, err := http.ReadRequest(buffered)
	if err != nil || request.Method != http.MethodConnect {
		return
	}
	g.mu.Lock()
	g.asked = append(g.asked, request.Host)
	g.mu.Unlock()
	if request.Host != googleIssuerHost {
		_, _ = io.WriteString(client, "HTTP/1.1 403 Forbidden\r\n\r\n")
		return
	}
	server, err := net.Dial("tcp", upstream)
	if err != nil {
		_, _ = io.WriteString(client, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
		return
	}
	defer server.Close()
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	go func() {
		_, _ = io.Copy(server, buffered)
		if half, ok := server.(interface{ CloseWrite() error }); ok {
			_ = half.CloseWrite()
		}
	}()
	_, _ = io.Copy(client, server)
}

func googleIssuerCertificate(t *testing.T) (authorityPEM []byte, leaf tls.Certificate) {
	t.Helper()
	now := time.Now()
	authorityKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("the test authority's key: %v", err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "listener test authority for Google's issuer"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	authorityDER, err := x509.CreateCertificate(rand.Reader, template, template, &authorityKey.PublicKey, authorityKey)
	if err != nil {
		t.Fatalf("the test authority's certificate: %v", err)
	}
	authority, err := x509.ParseCertificate(authorityDER)
	if err != nil {
		t.Fatalf("parse the test authority's certificate: %v", err)
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("the stand-in's key: %v", err)
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: googleIssuerName},
		DNSNames:     []string{googleIssuerName},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}, authority, &leafKey.PublicKey, authorityKey)
	if err != nil {
		t.Fatalf("the stand-in's certificate: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: authorityDER}), tls.Certificate{Certificate: [][]byte{leafDER}, PrivateKey: leafKey}
}
