package main

import (
	"bufio"
	"context"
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
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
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

// A fresh listener pod whose issuer answers discovery and its key set at once accepts Dispatch's
// identity token from the moment it is ready: the real Dispatch client, holding only its projected
// token, makes its first call the moment the real binary's /healthz first answers 200, and that
// call is answered 200 on the identity token inside the client's own 5 s window, any
// identity_unchecked 503 it meets along the way tried again as the client does (Client.do). The
// row logs the time from that first 200 to the accepted call, which is what a Dispatch call
// made at a new pod's readiness waits: the listener reads its issuer in the background from its
// start (oidc.LazyVerifier.Run), and the key set at the first token.
func TestAFreshListenerAcceptsDispatchsIdentityTokenAtReadinessInsideItsWindow(t *testing.T) {
	t.Parallel()
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "listener-readiness-key")
	tokenFile := filepath.Join(t.TempDir(), "listener-account-token")
	if err := os.WriteFile(tokenFile, []byte(issuer.Mint(t, key, issuer.Claims(listenerListedSubject, listenerTestAudience))+"\n"), 0o600); err != nil {
		t.Fatalf("write the account token: %v", err)
	}
	listener := startListenerProcess(t, cmdtest.Build(t, "envoy-listener"), testnats.URL(t), "identity-at-readiness",
		"ENVOY_OIDC_ISSUER="+issuer.URL(), "ENVOY_OIDC_AUDIENCE="+listenerTestAudience)
	base := "http://127.0.0.1:" + strconv.Itoa(listener.port)

	const readinessWindow = 60 * time.Second
	probeCtx, cancelProbe := context.WithTimeout(testwait.Context(t), readinessWindow)
	defer cancelProbe()
	probe, err := http.NewRequestWithContext(probeCtx, http.MethodGet, base+"/healthz", nil)
	if err != nil {
		t.Fatalf("build the /healthz request: %v", err)
	}

	var ready time.Time
	if !testwait.Holds(readinessWindow, 5*time.Millisecond, func() bool {
		response, err := http.DefaultClient.Do(probe)
		if err == nil {
			_ = response.Body.Close()
			if response.StatusCode == http.StatusOK {
				ready = time.Now()
				return true
			}
		}
		select {
		case <-listener.Exited:
			t.Fatalf("the listener exited before it was ready:\n%s", listener.Output.String())
		default:
		}
		return false
	}) {
		t.Fatalf("the listener's /healthz never answered 200 within %s:\n%s", readinessWindow, listener.Output.String())
	}
	client := dispatchenvoy.New(base, dispatchenvoy.WithAccountTokenFile(tokenFile))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err = client.ListInterests(ctx, "")
	took := time.Since(ready)
	t.Logf("the first identity call at readiness was accepted %s after /healthz first answered 200", took.Round(time.Millisecond))
	if err != nil {
		t.Fatalf("Dispatch's first call at readiness = %v after %s, want it answered 200 on its identity token\n%s", err, took, listener.Output.String())
	}
	if window := 5 * time.Second; took >= window {
		t.Fatalf("Dispatch's first call at readiness took %s, want it inside the client's window of %s", took, window)
	}
	_, metrics := do(t, mustRequest(t, http.MethodGet, base+"/metrics"))
	if !strings.Contains(metrics, `envoy_listener_requests_total{credential="oidc",`) {
		t.Fatalf("/metrics counts no admission on the identity token:\n%s", metrics)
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
	claims := g.issuer.Claims("118000000000000000001", listenerGoogleAudience)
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
