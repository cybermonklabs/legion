package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	cipheridentity "github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	testAudience = "legion-broker-dev"
	testAccount  = "system:serviceaccount:example-ns:example-worker"
)

// testStart is the moment each row's fake clock starts at, which the issuer and every verifier of
// the row read. It lies in the wall clock's past, so a moment left on the wall clock fails its row:
// a verifier that read it would find each token expired, and an issuer that read it would stamp a
// token or a device grant that the fake's moments judge wrongly.
var testStart = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// lockedBuffer is the command's stderr, read by the test while the command still writes it.
type lockedBuffer = logtest.Buffer

var listening = regexp.MustCompile(`issuer listening url=(\S+)`)

// awaitListening waits for the command to log its URL on stderr and answers it.
func awaitListening(t *testing.T, stderr *lockedBuffer) string {
	t.Helper()
	line := testwait.Next(t, "the issuer's line naming its URL", stderr.Stream(), listening.MatchString)
	return listening.FindStringSubmatch(line)[1]
}

// endedContext is a context ended before the command runs, for a row that pins a usage refusal:
// a refusal exits 2 before any issuer runs, and a flag the command wrongly takes reaches serve,
// which writes its files and returns 0 at its first select, an exit the row reports.
func endedContext() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// TestTheTokenFileVerifiesAgainstTheIssuerAndIsRewrittenBeforeItLapses runs the issuer with a
// lifetime of seconds: the file it writes before it reports its URL holds a token the broker's own
// verifier accepts for the account and audience asked for, bound to a pod and living exactly the
// lifetime, and four fifths of the way through that life the file holds a new token for the same
// pod, as a kubelet rewrites a projected token. The issuer and the verifier read one clock, the
// row's fake, which starts at testStart: a verifier on the wall clock would refuse each token as
// expired, so the row passes only with issuance and expiry on the one fake.
func TestTheTokenFileVerifiesAgainstTheIssuerAndIsRewrittenBeforeItLapses(t *testing.T) {
	// The row's own lifetime, not tokenLifetime: a minter that minted its own whatever serve is
	// given fails the life read below.
	const lifetime = 6 * time.Second
	fake := clocktest.New(testStart)
	file := filepath.Join(t.TempDir(), "token")
	var stderr lockedBuffer
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() {
		done <- serve(ctx, fake, []tokenSpec{{audience: testAudience, account: testAccount, file: file}}, nil, codeFlow{}, lifetime, &stderr)
	}()
	t.Cleanup(func() {
		cancel()
		if code := testwait.Receive(t, "serve's return once its context ended", done); code != 0 {
			t.Errorf("serve returned %d after its context ended, want 0\n%s", code, stderr.String())
		}
	})

	issuerURL := awaitListening(t, &stderr)
	// The broker's own verifier of a projected token, the kubernetes identity provider's, judging
	// exp on the row's fake, the clock the issuer stamps its tokens on. Its reads of the issuer wait
	// at the test's give-up (testwait.BoundArm), not the wall clock's 10-second bounds: the row
	// measures the token file, not those bounds.
	pods, err := kubernetes.New(kubernetes.Config{Issuers: []oidc.NamedIssuer{{URL: issuerURL}}, Clock: fake, WaitArm: testwait.BoundArm(t)})
	if err != nil {
		t.Fatalf("kubernetes.New: %v", err)
	}
	verifier := pods.PodVerifier([]string{testAudience})
	readRaw := func() string {
		t.Helper()
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read the token file the issuer reported written: %v", err)
		}
		return strings.TrimSpace(string(raw))
	}
	verify := func(token string) cipheridentity.AccountClaims {
		t.Helper()
		claims, err := verifier.VerifyAccount(context.Background(), token)
		if err != nil {
			t.Fatalf("the token in %s does not verify against the issuer it names: %v", file, err)
		}
		return claims
	}

	first := readRaw()
	claims := verify(first)
	if claims.Subject != testAccount || claims.PodUID == "" || claims.Expiry.Sub(claims.IssuedAt) != lifetime {
		t.Fatalf("the token names subject %q, pod %q and a life of %s, want %s, a pod, and %s",
			claims.Subject, claims.PodUID, claims.Expiry.Sub(claims.IssuedAt), testAccount, lifetime)
	}
	if !claims.IssuedAt.Equal(testStart) || !claims.Expiry.Equal(testStart.Add(lifetime)) {
		t.Fatalf("the first token is issued at %s and expires at %s, want %s and %s: minted as serve began, on its clock",
			claims.IssuedAt.UTC(), claims.Expiry.UTC(), testStart, testStart.Add(lifetime))
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("the token file's mode is %v, want 0600: it is a credential", info.Mode().Perm())
	}

	// The rewrite comes before the lapse: its tick is armed four fifths of the way through the
	// first token's life, and until the clock reaches it the file holds the first token.
	rewriteAt := testStart.Add(lifetime * 4 / 5)
	fake.AwaitArmedAt(t, "the token file's rewrite, four fifths of the way through the first token's life", rewriteAt)
	if raw := readRaw(); raw != first {
		t.Fatalf("the token file holds %s before its rewrite's moment, want its first token %s", raw, first)
	}
	fake.Set(rewriteAt)
	// clock.Ticker arms the tick after the rewrite only once the rewrite has returned, so once it
	// is armed the file holds the new token.
	fake.AwaitArmedAt(t, "the tick after the rewrite, armed once the rewrite is done", testStart.Add(lifetime*8/5))
	second := readRaw()
	if second == first {
		t.Fatalf("the token file still holds its first token %s once its rewrite at %s is done", first, rewriteAt)
	}
	rewritten := verify(second)
	if rewritten.PodUID != claims.PodUID || rewritten.Subject != testAccount {
		t.Fatalf("the rewritten token names %s's pod %q, want %s's pod %q kept across rewrites", rewritten.Subject, rewritten.PodUID, testAccount, claims.PodUID)
	}
	// The issuer writes whole Unix seconds (mintToken's now.Unix()): the rewrite at start + 4.8 s
	// is issued at start + 4 s, and its expiry, start + 10.8 s, is written start + 10 s.
	wantIssued, wantExpiry := testStart.Add(4*time.Second), testStart.Add(10*time.Second)
	if !rewritten.IssuedAt.Equal(wantIssued) || !rewritten.Expiry.Equal(wantExpiry) || rewritten.Expiry.Sub(rewritten.IssuedAt) != lifetime {
		t.Fatalf("the rewritten token is issued at %s and expires at %s, a life of %s; want %s, %s and %s",
			rewritten.IssuedAt.UTC(), rewritten.Expiry.UTC(), rewritten.Expiry.Sub(rewritten.IssuedAt), wantIssued, wantExpiry, lifetime)
	}
}

// TestRunRefusesATokenItCannotMint pins the usage refusals: a --token that names no file, and one
// whose subject is not a ServiceAccount, each exit 2 naming what is wrong, before any issuer runs.
func TestRunRefusesATokenItCannotMint(t *testing.T) {
	for _, tc := range []struct{ value, says string }{
		{"legion-broker-dev=" + testAccount, "want <audience>=<service account>=<file>"},
		{"legion-broker-dev=ada@example.com=" + filepath.Join(t.TempDir(), "token"), `service account "ada@example.com" is not system:serviceaccount:<namespace>:<name>`},
	} {
		var stderr lockedBuffer
		if code := run(endedContext(), clocktest.New(testStart), []string{"--token", tc.value}, &stderr); code != exitUsageError || !strings.Contains(stderr.String(), tc.says) {
			t.Errorf("--token %s: exit %d, stderr %q; want %d saying %q", tc.value, code, stderr.String(), exitUsageError, tc.says)
		}
	}
}

const (
	testClientID       = "dispatch-dev"
	testClientSecret   = "dev-client-secret"
	brokerClientID     = "broker-dev"
	brokerClientSecret = "broker-dev-client-secret"
	deviceClientID     = "listener-dev"
	deviceClientSecret = "listener-dev-client-secret"
	// deviceCodeGrant is RFC 8628's grant type, which x/oauth2 spells in a package its users
	// cannot import.
	deviceCodeGrant = "urn:ietf:params:oauth:grant-type:device_code"
	// testCallback is the callback each code-flow client registers, a loopback one with no
	// port, and testRedirect the one its authorizations name, at the port its server bound.
	testCallback = "http://127.0.0.1/auth/callback"
	testRedirect = "http://127.0.0.1:1/auth/callback"
	testDomain   = "d.example"
)

// noRedirects hands back each redirect rather than following it, so a test reads where the
// issuer sends the browser.
var noRedirects = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// startRun runs the command on c with args until the test ends, and answers the URL it logs.
func startRun(t *testing.T, c *clocktest.Fake, args ...string) string {
	t.Helper()
	url, _ := startRunLogging(t, c, args...)
	return url
}

// startRunLogging is startRun that answers the command's stderr too, which the test reads while
// the command still writes it.
func startRunLogging(t *testing.T, c *clocktest.Fake, args ...string) (string, *lockedBuffer) {
	t.Helper()
	var stderr lockedBuffer
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() { done <- run(ctx, c, args, &stderr) }()
	t.Cleanup(func() {
		cancel()
		if code := testwait.Receive(t, "run's return once its context ended", done); code != 0 {
			t.Errorf("run returned %d after its context ended, want 0\n%s", code, stderr.String())
		}
	})
	return awaitListening(t, &stderr), &stderr
}

// discoveryEndpoints reads the issuer's discovery document and answers the authorization and
// token endpoints it names, failing the test unless they are the issuer's own.
func discoveryEndpoints(t *testing.T, issuerURL string) (authorization, token string) {
	t.Helper()
	response, err := http.Get(issuerURL + "/.well-known/openid-configuration")
	if err != nil {
		t.Fatal(err)
	}
	var discovery struct {
		AuthorizationEndpoint string `json:"authorization_endpoint"`
		TokenEndpoint         string `json:"token_endpoint"`
	}
	err = json.NewDecoder(response.Body).Decode(&discovery)
	response.Body.Close()
	if err != nil || discovery.AuthorizationEndpoint != issuerURL+"/authorize" || discovery.TokenEndpoint != issuerURL+"/token" {
		t.Fatalf("discovery = %+v (%v), want the authorization and token endpoints at %s", discovery, err, issuerURL)
	}
	return discovery.AuthorizationEndpoint, discovery.TokenEndpoint
}

// secretFile writes content to a file of t's own and answers its path.
func secretFile(t *testing.T, content string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "client-secret")
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// authorizeURL is the authorization request the confidential client clientID sends the browser
// to, naming testRedirect.
func authorizeURL(endpoint, clientID, state, nonce string) string {
	return authorizeURLTo(endpoint, clientID, testRedirect, state, nonce)
}

// authorizeURLTo is the authorization request the confidential client clientID sends the browser
// to, naming redirect as its redirect URI.
func authorizeURLTo(endpoint, clientID, redirect, state, nonce string) string {
	return endpoint + "?" + url.Values{
		"client_id":     {clientID},
		"response_type": {"code"},
		"scope":         {"openid email"},
		"redirect_uri":  {redirect},
		"state":         {state},
		"nonce":         {nonce},
	}.Encode()
}

// authorize follows authURL as a browser does and answers the code the issuer redirects back to
// testRedirect with, failing unless it redirects there with state.
func authorize(t *testing.T, authURL, state string) string {
	t.Helper()
	response, err := noRedirects.Get(authURL)
	if err != nil {
		t.Fatalf("GET %s: %v", authURL, err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	location, err := url.Parse(response.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	query := location.Query()
	location.RawQuery = ""
	if response.StatusCode != http.StatusFound || location.String() != testRedirect || query.Get("state") != state || query.Get("code") == "" {
		t.Fatalf("GET %s: status %d to %q (%s), want 302 to %s with state %s and a code", authURL, response.StatusCode, response.Header.Get("Location"), body, testRedirect, state)
	}
	return query.Get("code")
}

// postAs posts form to endpoint as clientID authenticating with secret, and answers the status
// and the body.
func postAs(t *testing.T, endpoint, clientID, secret string, form url.Values) (int, []byte) {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.SetBasicAuth(clientID, secret)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("POST %s: %v", endpoint, err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	return response.StatusCode, body
}

// exchangeCode posts code to the token endpoint as clientID authenticating with secret, and
// answers the status and body.
func exchangeCode(t *testing.T, endpoint, clientID, code, secret string) (int, []byte) {
	t.Helper()
	return postAs(t, endpoint, clientID, secret, url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {testRedirect}})
}

// idTokenClaims is the payload of the compact JWT raw, whose signature the caller has verified.
func idTokenClaims(t *testing.T, raw string) map[string]any {
	t.Helper()
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		t.Fatalf("the ID token %q is not a compact JWT", raw)
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims map[string]any
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatal(err)
	}
	return claims
}

// TestTheSignInControlRefusesACallerOffLoopback sends /_dev/sign-in-as a request from an address
// that is not loopback: it is refused 403 and queues nobody, so the issuer, which has no default
// person, still refuses the next authorization.
func TestTheSignInControlRefusesACallerOffLoopback(t *testing.T) {
	issuer := oidctest.NewOn(t, clocktest.New(testStart))
	issuer.EnableCodeFlow(issuer.PublishKey(t, "signing-key"), testClientID, testClientSecret, testCallback)
	request := httptest.NewRequest(http.MethodPost, "/_dev/sign-in-as", strings.NewReader(`{"sub":"mallory","email":"mallory@d.example","email_verified":true,"hd":"d.example"}`))
	request.RemoteAddr = "192.0.2.1:40000"
	recorder := httptest.NewRecorder()
	signInAsHandler(issuer).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("POST /_dev/sign-in-as from %s: status %d, want 403", request.RemoteAddr, recorder.Code)
	}
	response, err := noRedirects.Get(authorizeURL(issuer.URL()+"/authorize", testClientID, "state", "nonce"))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "no sign-in queued") {
		t.Fatalf("the authorization after a refused sign-in: status %d (%s), want 400, nobody queued", response.StatusCode, body)
	}
}

// TestTheCodeFlowRedirectsOnlyToTheRegisteredCallback gives --code-flow a loopback callback with
// no port, as each local stack registers its broker's or Dispatch's before that server binds a
// port the OS chooses: an authorization naming that callback at the port its server bound is
// redirected there, and one naming any other address is refused 400 and sends the browser
// nowhere.
func TestTheCodeFlowRedirectsOnlyToTheRegisteredCallback(t *testing.T) {
	issuerURL := startRun(t, clocktest.New(testStart), "--code-flow", testClientID+"="+secretFile(t, testClientSecret)+"="+testCallback, "--sign-in-as", "alice@d.example")
	authorizeEndpoint, _ := discoveryEndpoints(t, issuerURL)
	authorize(t, authorizeURL(authorizeEndpoint, testClientID, "state-1", "nonce-1"), "state-1")

	for _, foreign := range []string{"http://attacker.example/auth/callback", "http://127.0.0.1:1/auth/other", "http://localhost:1/auth/callback"} {
		response, err := noRedirects.Get(authorizeURLTo(authorizeEndpoint, testClientID, foreign, "state-2", "nonce-2"))
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(response.Body)
		response.Body.Close()
		if response.StatusCode != http.StatusBadRequest || response.Header.Get("Location") != "" || !strings.Contains(string(body), "redirect_uri_mismatch") {
			t.Errorf("an authorization naming %s: status %d to %q (%s), want 400 redirect_uri_mismatch and no redirect", foreign, response.StatusCode, response.Header.Get("Location"), body)
		}
	}
}

// TestOneIssuerServesTwoClients gives --code-flow twice, Dispatch's client and the secrets
// broker's, as Dispatch's browser suite runs both against one issuer: the one issuer process
// serves both, each completes an authorization-code exchange with its own secret, and the ID
// token each is issued names its own client as the audience and the default person. A code
// issued to one client is not the other's to exchange, and neither authenticates with the
// other's secret.
func TestOneIssuerServesTwoClients(t *testing.T) {
	ctx := testwait.Context(t)
	fake := clocktest.New(testStart)
	issuerURL := startRun(t, fake,
		"--code-flow", testClientID+"="+secretFile(t, testClientSecret)+"="+testCallback,
		"--code-flow", brokerClientID+"="+secretFile(t, brokerClientSecret)+"="+testCallback,
		"--sign-in-as", "alice@d.example")
	authorizeEndpoint, tokenEndpoint := discoveryEndpoints(t, issuerURL)
	signIn := func(clientID, secret, nonce string) map[string]any {
		t.Helper()
		state := "state-" + nonce
		code := authorize(t, authorizeURL(authorizeEndpoint, clientID, state, nonce), state)
		status, body := exchangeCode(t, tokenEndpoint, clientID, code, secret)
		var tokens struct {
			IDToken string `json:"id_token"`
		}
		if err := json.Unmarshal(body, &tokens); status != http.StatusOK || err != nil {
			t.Fatalf("%s's token exchange: status %d, body %s, want 200 with an ID token", clientID, status, body)
		}
		keys, err := oidc.NewKeys(ctx, issuerURL, oidc.WithWaitArm(testwait.BoundArm(t)))
		if err != nil {
			t.Fatal(err)
		}
		verifier := oidc.NewWithKeysOn(issuerURL, clientID, keys, fake)
		verified, err := verifier.Verify(ctx, tokens.IDToken)
		if err != nil || verified.Nonce != nonce {
			t.Fatalf("%s's ID token verifies %v with nonce %q, want verified with nonce %q", clientID, err, verified.Nonce, nonce)
		}
		return idTokenClaims(t, tokens.IDToken)
	}

	for _, client := range []struct{ clientID, secret string }{
		{testClientID, testClientSecret},
		{brokerClientID, brokerClientSecret},
	} {
		claims := signIn(client.clientID, client.secret, "nonce-"+client.clientID)
		if claims["aud"] != client.clientID || claims["email"] != "alice@d.example" || claims["hd"] != testDomain {
			t.Errorf("%s's ID token: aud %#v, email %#v, hd %#v, want %q, alice@d.example and %s", client.clientID, claims["aud"], claims["email"], claims["hd"], client.clientID, testDomain)
		}
	}

	code := authorize(t, authorizeURL(authorizeEndpoint, testClientID, "state-crossed", "nonce-crossed"), "state-crossed")
	if status, body := exchangeCode(t, tokenEndpoint, brokerClientID, code, brokerClientSecret); status != http.StatusBadRequest || !strings.Contains(string(body), "invalid_grant") {
		t.Errorf("the broker exchanging Dispatch's code: status %d, body %s, want 400 invalid_grant", status, body)
	}
	if status, body := exchangeCode(t, tokenEndpoint, brokerClientID, code, testClientSecret); status != http.StatusUnauthorized || !strings.Contains(string(body), "invalid_client") {
		t.Errorf("the broker authenticating with Dispatch's secret: status %d, body %s, want 401 invalid_client", status, body)
	}
}

// TestRunRefusesACodeFlowItCannotServe pins the usage refusals of --code-flow, --device-flow and
// --sign-in-as, each exit 2 naming what is wrong before any issuer runs: a --code-flow with no
// secret file or no callback, a callback that is not an absolute http or https URL or that
// carries a fragment (RFC 6749 section 3.1.2), a secret file that cannot be read or holds only
// whitespace, one client id named twice by either flag or once by each, --sign-in-as with no flow
// to sign in at, and a --sign-in-as that is not an email address.
func TestRunRefusesACodeFlowItCannotServe(t *testing.T) {
	secret := secretFile(t, testClientSecret)
	client := testClientID + "=" + secret + "=" + testCallback
	for _, tc := range []struct {
		args []string
		says string
	}{
		{[]string{"--code-flow", testClientID}, "want <client id>=<client secret file>=<redirect URI>"},
		{[]string{"--code-flow", testClientID + "=" + secret}, "want <client id>=<client secret file>=<redirect URI>"},
		{[]string{"--code-flow", testClientID + "=" + secret + "=/auth/callback"}, `the redirect URI "/auth/callback" is not an absolute http or https URL`},
		{[]string{"--code-flow", testClientID + "=" + secret + "=javascript:alert(1)"}, `the redirect URI "javascript:alert(1)" is not an absolute http or https URL`},
		{[]string{"--code-flow", testClientID + "=" + secret + "=" + testCallback + "#top"}, `the redirect URI "` + testCallback + `#top" carries a fragment`},
		{[]string{"--code-flow", testClientID + "=" + secret + "=http://:80/auth/callback"}, `the redirect URI "http://:80/auth/callback" is not an absolute http or https URL`},
		{[]string{"--code-flow", testClientID + "=" + filepath.Join(t.TempDir(), "missing") + "=" + testCallback}, "read the client secret"},
		{[]string{"--code-flow", testClientID + "=" + secretFile(t, " \n") + "=" + testCallback}, "is empty"},
		{[]string{"--code-flow", client, "--code-flow", client}, "--code-flow names client " + testClientID + " twice"},
		{[]string{"--sign-in-as", "alice@d.example"}, "--sign-in-as needs --code-flow"},
		{[]string{"--code-flow", client, "--sign-in-as", "alice"}, `--sign-in-as "alice" is not an email address`},
		{[]string{"--code-flow", client, "--sign-in-group", "dispatch-members"}, "--sign-in-group needs --sign-in-as"},
		{[]string{"--device-flow", testClientID + "=" + secret, "--device-flow", testClientID + "=" + secret}, "--device-flow names client " + testClientID + " twice"},
		{[]string{"--code-flow", client, "--device-flow", testClientID + "=" + secret}, "--device-flow names client " + testClientID + ", which --code-flow serves"},
	} {
		var stderr lockedBuffer
		code := run(endedContext(), clocktest.New(testStart), tc.args, &stderr)
		if code != exitUsageError || !strings.Contains(stderr.String(), tc.says) {
			t.Errorf("%q: exit %d, stderr %q; want %d saying %q", tc.args, code, stderr.String(), exitUsageError, tc.says)
		}
	}
}

// deviceAuthorization is the answer a device authorization request gets (RFC 8628 section 3.2).
type deviceAuthorization struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	ExpiresIn               int    `json:"expires_in"`
	Interval                int    `json:"interval"`
}

// deviceEndpoint reads the issuer's discovery document and answers the device authorization
// endpoint it names, failing the test unless it is the issuer's own and the document names the
// device code grant among the grants it supports.
func deviceEndpoint(t *testing.T, issuerURL string) string {
	t.Helper()
	response, err := http.Get(issuerURL + "/.well-known/openid-configuration")
	if err != nil {
		t.Fatal(err)
	}
	var discovery struct {
		DeviceAuthorizationEndpoint string   `json:"device_authorization_endpoint"`
		GrantTypesSupported         []string `json:"grant_types_supported"`
	}
	err = json.NewDecoder(response.Body).Decode(&discovery)
	response.Body.Close()
	if err != nil || discovery.DeviceAuthorizationEndpoint != issuerURL+"/device_authorization" || !slices.Contains(discovery.GrantTypesSupported, deviceCodeGrant) {
		t.Fatalf("discovery = %+v (%v), want the device authorization endpoint at %s and %s among the grant types", discovery, err, issuerURL, deviceCodeGrant)
	}
	return discovery.DeviceAuthorizationEndpoint
}

// deviceAuthorize asks endpoint for a device authorization as clientID, which sends no secret
// because a device keeps none, and answers the status and the body.
func deviceAuthorize(t *testing.T, endpoint, clientID string) (int, []byte) {
	t.Helper()
	response, err := http.PostForm(endpoint, url.Values{"client_id": {clientID}, "scope": {"openid email"}})
	if err != nil {
		t.Fatalf("POST %s: %v", endpoint, err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	return response.StatusCode, body
}

// pollDevice polls the token endpoint with deviceCode as clientID authenticating with secret,
// the way a device waiting on a person does, and answers the status and the body.
func pollDevice(t *testing.T, endpoint, clientID, deviceCode, secret string) (int, []byte) {
	t.Helper()
	return postAs(t, endpoint, clientID, secret, url.Values{"grant_type": {deviceCodeGrant}, "device_code": {deviceCode}})
}

// approveDeviceCode asks the issuer's loopback control route to approve userCode, as the person
// who read it off the device types it in, and answers the status and the body.
func approveDeviceCode(t *testing.T, issuerURL, userCode string) (int, string) {
	t.Helper()
	body, err := json.Marshal(map[string]string{"user_code": userCode})
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.Post(issuerURL+"/_dev/approve-device-code", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST /_dev/approve-device-code: %v", err)
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(answer)
}

// TestTheDeviceFlowSignsInOnceTheUserCodeIsApproved drives the command through --device-flow, the
// whole RFC 8628 exchange over HTTP against the running process: discovery names the device
// authorization endpoint and the grant; a device authorization answers the two codes and where
// to type one in; the poll before anyone approves is authorization_pending; the approval at
// /_dev/approve-device-code signs in --sign-in-as's person, whom the next poll's ID token names
// for this client; and a person queued at /_dev/sign-in-as is the next approval's. A device code
// the issuer never issued, one redeemed already and a user code nothing waits on are each
// refused, and a grant polled once its advertised life has passed on the issuer's clock, the
// row's fake, is expired_token.
func TestTheDeviceFlowSignsInOnceTheUserCodeIsApproved(t *testing.T) {
	ctx := testwait.Context(t)
	fake := clocktest.New(testStart)
	// The trailing newline is the file's, not the secret's.
	issuerURL := startRun(t, fake, "--device-flow", deviceClientID+"="+secretFile(t, deviceClientSecret+"\n"), "--sign-in-as", "Alice@D.example")
	_, tokenEndpoint := discoveryEndpoints(t, issuerURL)
	endpoint := deviceEndpoint(t, issuerURL)
	keys, err := oidc.NewKeys(ctx, issuerURL, oidc.WithWaitArm(testwait.BoundArm(t)))
	if err != nil {
		t.Fatal(err)
	}
	verifier := oidc.NewWithKeysOn(issuerURL, deviceClientID, keys, fake)

	ask := func() deviceAuthorization {
		t.Helper()
		status, body := deviceAuthorize(t, endpoint, deviceClientID)
		var authorization deviceAuthorization
		if err := json.Unmarshal(body, &authorization); status != http.StatusOK || err != nil {
			t.Fatalf("the device authorization: status %d, body %s (%v), want 200 with the codes", status, body, err)
		}
		return authorization
	}
	signedIn := func(deviceCode string) map[string]any {
		t.Helper()
		status, body := pollDevice(t, tokenEndpoint, deviceClientID, deviceCode, deviceClientSecret)
		var tokens struct {
			IDToken      string `json:"id_token"`
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
		}
		if err := json.Unmarshal(body, &tokens); status != http.StatusOK || err != nil || tokens.AccessToken == "" || tokens.RefreshToken == "" {
			t.Fatalf("the poll after the approval: status %d, body %s (%v), want 200 with an ID token, an access token and a refresh token", status, body, err)
		}
		if _, err := verifier.Verify(ctx, tokens.IDToken); err != nil {
			t.Fatalf("the device grant's ID token does not verify against the issuer that signed it: %v", err)
		}
		return idTokenClaims(t, tokens.IDToken)
	}

	authorization := ask()
	if authorization.DeviceCode == "" || len(authorization.UserCode) < 8 || authorization.ExpiresIn <= 0 || authorization.Interval <= 0 ||
		authorization.VerificationURI == "" || authorization.VerificationURIComplete != authorization.VerificationURI+"?user_code="+url.QueryEscape(authorization.UserCode) {
		t.Fatalf("the device authorization %+v, want a device code, a typable user code, both verification URIs, a life and a poll interval", authorization)
	}
	if status, body := pollDevice(t, tokenEndpoint, deviceClientID, authorization.DeviceCode, deviceClientSecret); status != http.StatusBadRequest || !strings.Contains(string(body), "authorization_pending") {
		t.Fatalf("the poll before anyone approved: status %d, body %s, want 400 authorization_pending", status, body)
	}
	// The person types the code in as they read it off the device, case and all.
	if status, body := approveDeviceCode(t, issuerURL, strings.ToLower(authorization.UserCode)); status != http.StatusNoContent {
		t.Fatalf("POST /_dev/approve-device-code: status %d, body %s, want 204", status, body)
	}
	if status, body := approveDeviceCode(t, issuerURL, authorization.UserCode); status != http.StatusBadRequest || !strings.Contains(body, "approved already") {
		t.Errorf("approving the same user code twice: status %d, body %s, want 400 saying it was approved already", status, body)
	}
	if claims := signedIn(authorization.DeviceCode); claims["aud"] != deviceClientID || claims["email"] != "alice@d.example" || claims["hd"] != testDomain {
		t.Errorf("the ID token: aud %#v, email %#v, hd %#v, want %q, alice@d.example and %s", claims["aud"], claims["email"], claims["hd"], deviceClientID, testDomain)
	}

	if status, body := pollDevice(t, tokenEndpoint, deviceClientID, authorization.DeviceCode, deviceClientSecret); status != http.StatusBadRequest || !strings.Contains(string(body), "invalid_grant") {
		t.Errorf("the poll with a device code redeemed already: status %d, body %s, want 400 invalid_grant", status, body)
	}
	if status, body := pollDevice(t, tokenEndpoint, deviceClientID, "no-such-device-code", deviceClientSecret); status != http.StatusBadRequest || !strings.Contains(string(body), "invalid_grant") {
		t.Errorf("the poll with a device code the issuer never issued: status %d, body %s, want 400 invalid_grant", status, body)
	}
	if status, body := approveDeviceCode(t, issuerURL, "ZZZZ-ZZZZ"); status != http.StatusBadRequest || !strings.Contains(body, "ZZZZ-ZZZZ") {
		t.Errorf("approving a user code nothing is waiting on: status %d, body %s, want 400 naming ZZZZ-ZZZZ", status, body)
	}

	queued, err := json.Marshal(map[string]any{"sub": "bob-account", "email": "bob@d.example", "email_verified": true, "hd": testDomain})
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.Post(issuerURL+"/_dev/sign-in-as", "application/json", bytes.NewReader(queued))
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("POST /_dev/sign-in-as: status %d, want 204", response.StatusCode)
	}
	next := ask()
	if status, body := approveDeviceCode(t, issuerURL, next.UserCode); status != http.StatusNoContent {
		t.Fatalf("approving the second device authorization: status %d, body %s, want 204", status, body)
	}
	if claims := signedIn(next.DeviceCode); claims["email"] != "bob@d.example" {
		t.Errorf("the second ID token's email is %#v, want bob@d.example, the person queued at /_dev/sign-in-as", claims["email"])
	}

	// A grant lapses on the issuer's clock: once the fake has moved by the life the device
	// authorization advertised, its poll is expired_token. A grant issued, approved or polled for
	// on another clock than the fake's fails this step or the ones above.
	lapsing := ask()
	fake.Advance(time.Duration(lapsing.ExpiresIn) * time.Second)
	if status, body := pollDevice(t, tokenEndpoint, deviceClientID, lapsing.DeviceCode, deviceClientSecret); status != http.StatusBadRequest || !strings.Contains(string(body), "expired_token") {
		t.Errorf("the poll once the grant's advertised life of %ds has passed: status %d, body %s, want 400 expired_token", lapsing.ExpiresIn, status, body)
	}
}

// TestTheDeviceGrantIsAbsentWithoutTheFlag runs the command with --code-flow alone: its client
// signs a browser in, and the device authorization endpoint refuses that client invalid_client,
// as Google refuses a client not registered for limited-input devices. The approval control is
// not mounted at all.
func TestTheDeviceGrantIsAbsentWithoutTheFlag(t *testing.T) {
	issuerURL := startRun(t, clocktest.New(testStart), "--code-flow", testClientID+"="+secretFile(t, testClientSecret)+"="+testCallback, "--sign-in-as", "alice@d.example")
	if status, body := deviceAuthorize(t, issuerURL+"/device_authorization", testClientID); status != http.StatusUnauthorized || !strings.Contains(string(body), "invalid_client") {
		t.Errorf("a device authorization for a code-flow client: status %d, body %s, want 401 invalid_client", status, body)
	}
	if status, body := approveDeviceCode(t, issuerURL, "ABCD-EFGH"); status != http.StatusNotFound {
		t.Errorf("POST /_dev/approve-device-code without --device-flow: status %d, body %s, want 404, the route unmounted", status, body)
	}
}

// TestTheDeviceApprovalControlRefusesACallerOffLoopback sends /_dev/approve-device-code a request
// from an address that is not loopback: it is refused 403, as the sign-in control is, and
// approves nothing.
func TestTheDeviceApprovalControlRefusesACallerOffLoopback(t *testing.T) {
	issuer := oidctest.NewOn(t, clocktest.New(testStart))
	issuer.EnableDeviceFlow(issuer.PublishKey(t, "signing-key"), deviceClientID, deviceClientSecret)
	issuer.SignInByDefault(map[string]any{"sub": "alice", "email": "alice@d.example"})
	response, err := http.PostForm(issuer.URL()+"/device_authorization", url.Values{"client_id": {deviceClientID}})
	if err != nil {
		t.Fatal(err)
	}
	var authorization deviceAuthorization
	err = json.NewDecoder(response.Body).Decode(&authorization)
	response.Body.Close()
	if err != nil || authorization.UserCode == "" {
		t.Fatalf("the device authorization answered %+v (%v), want a user code", authorization, err)
	}
	request := httptest.NewRequest(http.MethodPost, "/_dev/approve-device-code", strings.NewReader(`{"user_code":"`+authorization.UserCode+`"}`))
	request.RemoteAddr = "192.0.2.1:40000"
	recorder := httptest.NewRecorder()
	approveDeviceCodeHandler(issuer).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("POST /_dev/approve-device-code from %s: status %d, want 403", request.RemoteAddr, recorder.Code)
	}
	status, body := postAs(t, issuer.URL()+"/token", deviceClientID, deviceClientSecret,
		url.Values{"grant_type": {deviceCodeGrant}, "device_code": {authorization.DeviceCode}})
	if status != http.StatusBadRequest || !strings.Contains(string(body), "authorization_pending") {
		t.Fatalf("the poll after a refused approval: status %d, body %s, want 400 authorization_pending", status, body)
	}
}

// postRefuseRefresh posts body to the issuer's /_dev/refuse-refresh, as the browser harness does
// to make Google refuse one person, and answers the status and the body.
func postRefuseRefresh(t *testing.T, issuerURL, body string) (int, string) {
	t.Helper()
	response, err := http.Post(issuerURL+"/_dev/refuse-refresh", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST /_dev/refuse-refresh: %v", err)
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(answer)
}

// signInFor completes one sign-in at the issuer whose endpoints are authorizeEndpoint and
// tokenEndpoint, as the person queued or else --sign-in-as's, and answers the refresh token the
// code exchange issued.
func signInFor(t *testing.T, authorizeEndpoint, tokenEndpoint, state string) string {
	t.Helper()
	code := authorize(t, authorizeURL(authorizeEndpoint, testClientID, state, "nonce-"+state), state)
	status, body := exchangeCode(t, tokenEndpoint, testClientID, code, testClientSecret)
	var tokens struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal(body, &tokens); status != http.StatusOK || err != nil || tokens.RefreshToken == "" {
		t.Fatalf("the code exchange of %s: status %d, body %s, want 200 with a refresh token", state, status, body)
	}
	return tokens.RefreshToken
}

// refreshAt posts one refresh with token to tokenEndpoint as Dispatch's client, and answers the
// status and the body.
func refreshAt(t *testing.T, tokenEndpoint, token string) (int, string) {
	t.Helper()
	status, body := postAs(t, tokenEndpoint, testClientID, testClientSecret, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {token}})
	return status, string(body)
}

// TestTheRefuseRefreshControlRefusesOnePersonsEarlierRefreshTokens makes the issuer refuse alice's
// refresh at POST /_dev/refuse-refresh, as Google refuses a suspended account's: it answers 204,
// the refresh token alice was issued before it answers invalid_grant, bob's is still served, and
// the token of the sign-in alice completes afterwards is served. A body that names no address is
// refused 400 and refuses nobody.
func TestTheRefuseRefreshControlRefusesOnePersonsEarlierRefreshTokens(t *testing.T) {
	issuerURL := startRun(t, clocktest.New(testStart), "--code-flow", testClientID+"="+secretFile(t, testClientSecret)+"="+testCallback, "--sign-in-as", "alice@d.example")
	authorizeEndpoint, tokenEndpoint := discoveryEndpoints(t, issuerURL)
	alice := signInFor(t, authorizeEndpoint, tokenEndpoint, "alice")
	bobClaims, err := json.Marshal(person("bob@d.example", ""))
	if err != nil {
		t.Fatal(err)
	}
	queued, err := http.Post(issuerURL+"/_dev/sign-in-as", "application/json", bytes.NewReader(bobClaims))
	if err != nil {
		t.Fatal(err)
	}
	queued.Body.Close()
	if queued.StatusCode != http.StatusNoContent {
		t.Fatalf("POST /_dev/sign-in-as for bob: status %d, want 204", queued.StatusCode)
	}
	bob := signInFor(t, authorizeEndpoint, tokenEndpoint, "bob")

	for _, body := range []string{`not json`, `{}`, `{"email": ""}`, `{"email": "  "}`} {
		if status, answer := postRefuseRefresh(t, issuerURL, body); status != http.StatusBadRequest {
			t.Errorf("POST /_dev/refuse-refresh %s: status %d (%s), want 400", body, status, answer)
		}
	}
	if status, body := refreshAt(t, tokenEndpoint, alice); status != http.StatusOK {
		t.Fatalf("alice's refresh after the refused requests: status %d, body %s, want 200", status, body)
	}

	if status, answer := postRefuseRefresh(t, issuerURL, `{"email": "alice@d.example"}`); status != http.StatusNoContent {
		t.Fatalf("POST /_dev/refuse-refresh for alice: status %d (%s), want 204", status, answer)
	}
	if status, body := refreshAt(t, tokenEndpoint, alice); status != http.StatusBadRequest || !strings.Contains(body, "invalid_grant") {
		t.Errorf("alice's refresh after the refusal: status %d, body %s, want 400 invalid_grant", status, body)
	}
	if status, body := refreshAt(t, tokenEndpoint, bob); status != http.StatusOK {
		t.Errorf("bob's refresh after alice's refusal: status %d, body %s, want 200", status, body)
	}
	aliceLater := signInFor(t, authorizeEndpoint, tokenEndpoint, "alice-later")
	if status, body := refreshAt(t, tokenEndpoint, aliceLater); status != http.StatusOK {
		t.Errorf("the refresh of alice's sign-in after the refusal: status %d, body %s, want 200", status, body)
	}
}

// TestTheRefuseRefreshControlRefusesACallerOffLoopback sends /_dev/refuse-refresh a request from an
// address that is not loopback: it is refused 403, as the sign-in control is, and alice's refresh
// is still served.
func TestTheRefuseRefreshControlRefusesACallerOffLoopback(t *testing.T) {
	issuer := oidctest.NewOn(t, clocktest.New(testStart))
	issuer.EnableCodeFlow(issuer.PublishKey(t, "signing-key"), testClientID, testClientSecret, testCallback)
	issuer.SignInByDefault(person("alice@d.example", ""))
	alice := signInFor(t, issuer.URL()+"/authorize", issuer.URL()+"/token", "alice")
	request := httptest.NewRequest(http.MethodPost, "/_dev/refuse-refresh", strings.NewReader(`{"email":"alice@d.example"}`))
	request.RemoteAddr = "192.0.2.1:40000"
	recorder := httptest.NewRecorder()
	refuseRefreshHandler(issuer).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("POST /_dev/refuse-refresh from %s: status %d, want 403", request.RemoteAddr, recorder.Code)
	}
	if status, body := refreshAt(t, issuer.URL()+"/token", alice); status != http.StatusOK {
		t.Fatalf("alice's refresh after a refused refusal: status %d, body %s, want 200", status, body)
	}
}

const (
	testRepository = "example-org/example-repo"
	testOwner      = "example-org"
	testWorkflow   = ".github/workflows/example-job.yaml"
	testRef        = "refs/heads/main"
	// testRun is the run's workflow as GitHub names it in workflow_ref and job_workflow_ref.
	testRun = testRepository + "/" + testWorkflow + "@" + testRef
	// testGitHubAudience is the audience a job asks for, BROKER_EXCHANGE_GITHUB_AUDIENCE's value.
	testGitHubAudience = "legion-broker-github"
)

// actionsLine is the line the issuer logs for each --actions-token: the request token's file,
// the run, and the request URL a job's ACTIONS_ID_TOKEN_REQUEST_URL takes.
var actionsLine = regexp.MustCompile(`dev-oidc-issuer: (\S+) holds the request token of (\S+)'s Actions run \(request URL (\S+)\)`)

// askActions asks requestURL for a run's token as a job's client asks GitHub: GET, with audience
// added to the URL's own query ("" for none) and bearer as the request token ("" for no
// Authorization header at all). It answers the status, the content type and the body.
func askActions(t *testing.T, requestURL, audience, bearer string) (int, string, []byte) {
	t.Helper()
	target := requestURL
	if audience != "" {
		target += "&audience=" + url.QueryEscape(audience)
	}
	request, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	if bearer != "" {
		request.Header.Set("Authorization", "bearer "+bearer)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, response.Header.Get("Content-Type"), body
}

// TestTheActionsTokenRequestAnswersInGitHubsShapes runs the issuer with --actions-token, as
// dev-broker.sh does, and asks the request URL it logs before its own URL the way a job's client
// asks GitHub's (packages/envoy/internal/cipherclient/testdata/github-actions-token.json). With
// the request token the file holds, the answer is 200 application/json whose one key is value: a
// token the issuer's own keys verify for the audience asked for, carrying the claims the broker's
// exchange reads of a workflow run, a new jti at each request, iat and nbf the issuer's present
// and an exp ten minutes on, each read exactly on the row's fake, which the verifier reads too.
// With no audience the token is for https://github.com/<owner>, as GitHub's is. With another
// bearer, or none, the answer is GitHub's 401 shape, with this issuer as its source, and holds no
// token.
func TestTheActionsTokenRequestAnswersInGitHubsShapes(t *testing.T) {
	ctx := testwait.Context(t)
	fake := clocktest.New(testStart)
	file := filepath.Join(t.TempDir(), "actions-request-token")
	issuerURL, stderr := startRunLogging(t, fake, "--actions-token", testRepository+"="+testWorkflow+"="+testRef+"="+file)

	logged := stderr.String()
	match := actionsLine.FindStringSubmatch(logged)
	if match == nil || match[1] != file || match[2] != testRun || strings.Index(logged, match[0]) > strings.Index(logged, "issuer listening") {
		t.Fatalf("the issuer logged %q, want %s's request token file %s and its request URL named before its own URL", logged, testRun, file)
	}
	requestURL := match[3]
	parsed, err := url.Parse(requestURL)
	if err != nil || !strings.HasPrefix(requestURL, issuerURL+"/_actions/token/") || parsed.Query().Get("api-version") != "2.0" {
		t.Fatalf("the request URL %s (%v) is not the issuer's /_actions/token/<n>?api-version=2.0", requestURL, err)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read the request token file the issuer reported written: %v", err)
	}
	requestToken := strings.TrimSpace(string(raw))
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if requestToken == "" || info.Mode().Perm() != 0o600 {
		t.Fatalf("the request token file holds %q with mode %v, want a token readable by its owner alone", requestToken, info.Mode().Perm())
	}

	// minted asks for audience with the request token and answers the claims of the token the
	// answer's value holds, once that token verifies against the issuer for that audience.
	minted := func(audience, verifiedFor string) map[string]any {
		t.Helper()
		status, contentType, body := askActions(t, requestURL, audience, requestToken)
		var answer map[string]any
		if err := json.Unmarshal(body, &answer); status != http.StatusOK || contentType != "application/json" || err != nil {
			t.Fatalf("the token request for %q: status %d, %s, body %s, want 200 application/json", audience, status, contentType, body)
		}
		value, isString := answer["value"].(string)
		if len(answer) != 1 || !isString || value == "" {
			t.Fatalf("the token request for %q answered %s, want the key value alone, holding a token", audience, body)
		}
		keys, err := oidc.NewKeys(ctx, issuerURL, oidc.WithWaitArm(testwait.BoundArm(t)))
		if err != nil {
			t.Fatal(err)
		}
		verifier := oidc.NewWithKeysOn(issuerURL, verifiedFor, keys, fake)
		if _, err := verifier.Verify(ctx, value); err != nil {
			t.Fatalf("the token asked for %q does not verify against the issuer for %s: %v", audience, verifiedFor, err)
		}
		return idTokenClaims(t, value)
	}

	first := minted(testGitHubAudience, testGitHubAudience)
	for claim, want := range map[string]any{
		"iss": issuerURL, "aud": testGitHubAudience, "sub": "repo:" + testRepository + ":ref:" + testRef,
		"repository": testRepository, "repository_owner": testOwner,
		"workflow_ref": testRun, "job_workflow_ref": testRun, "ref": testRef,
	} {
		if first[claim] != want {
			t.Errorf("the token's %s is %#v, want %#v", claim, first[claim], want)
		}
	}
	// Nothing moves the fake, so the token is issued at its start, iat and nbf both, and expires
	// ten minutes on.
	for claim, want := range map[string]time.Time{"iat": testStart, "nbf": testStart, "exp": testStart.Add(10 * time.Minute)} {
		if at, _ := first[claim].(float64); at != float64(want.Unix()) {
			t.Errorf("the token's %s is %v, want %d (%s)", claim, first[claim], want.Unix(), want)
		}
	}
	firstID, _ := first["jti"].(string)
	second := minted(testGitHubAudience, testGitHubAudience)
	if firstID == "" || second["jti"] == firstID {
		t.Errorf("two requests minted jti %q and %#v, want a new one each time: the broker takes each GitHub token once", firstID, second["jti"])
	}

	ownerAudience := "https://github.com/" + testOwner
	if unasked := minted("", ownerAudience); unasked["aud"] != ownerAudience {
		t.Errorf("a request with no audience minted aud %#v, want %s, as GitHub's does", unasked["aud"], ownerAudience)
	}

	for _, bearer := range []string{"not-the-request-token", ""} {
		status, contentType, body := askActions(t, requestURL, testGitHubAudience, bearer)
		var refusal map[string]any
		err := json.Unmarshal(body, &refusal)
		message, _ := refusal["errorMessage"].(string)
		if status != http.StatusUnauthorized || contentType != "application/json" || err != nil || len(refusal) != 3 ||
			refusal["source"] != "dev-oidc-issuer" || refusal["statusCode"] != float64(http.StatusUnauthorized) || message == "" {
			t.Errorf("the token request with bearer %q: status %d, %s, body %s, want 401 application/json {source, statusCode, errorMessage} as GitHub answers", bearer, status, contentType, body)
		}
		if strings.Contains(string(body), requestToken) {
			t.Errorf("the refusal of bearer %q holds the request token: %s", bearer, body)
		}
	}
}

// TestTheActionsTokenRequestRefusesACallerOffLoopback sends the token request, with the run's
// request token, from an address that is not loopback: it is refused 403 and holds no token, as
// the control routes refuse such a caller, while the same request from loopback is answered one.
func TestTheActionsTokenRequestRefusesACallerOffLoopback(t *testing.T) {
	fake := clocktest.New(testStart)
	issuer := oidctest.NewOn(t, fake)
	var stderr lockedBuffer
	spec := actionsSpec{repository: testRepository, workflow: testWorkflow, ref: testRef, requestToken: "the-request-token"}
	handler := actionsTokenHandler(fake, issuer, issuer.PublishKey(t, "signing-key"), &process{stderr: &stderr}, spec)
	for _, caller := range []struct {
		remote string
		want   int
	}{
		{"192.0.2.1:40000", http.StatusForbidden},
		{"127.0.0.1:40000", http.StatusOK},
	} {
		request := httptest.NewRequest(http.MethodGet, "/_actions/token/1?api-version=2.0&audience="+testGitHubAudience, nil)
		request.RemoteAddr = caller.remote
		request.Header.Set("Authorization", "bearer "+spec.requestToken)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != caller.want {
			t.Errorf("the token request from %s: status %d (%s), want %d", caller.remote, recorder.Code, recorder.Body.String(), caller.want)
		}
		if caller.want != http.StatusOK && strings.Contains(recorder.Body.String(), `"value"`) {
			t.Errorf("the refusal of %s holds a token: %s", caller.remote, recorder.Body.String())
		}
	}
}

// TestRunRefusesAnActionsTokenItCannotServe pins the usage refusals of --actions-token, each exit
// 2 naming what is wrong before any issuer runs: a value with a part missing or empty, a
// repository that is not <owner>/<name>, a workflow path that is not a file under
// .github/workflows/, where GitHub runs every workflow from, and a ref that is not
// refs/<kind>/<name>. Each would mint a token no exchange entry can name.
func TestRunRefusesAnActionsTokenItCannotServe(t *testing.T) {
	file := filepath.Join(t.TempDir(), "actions-request-token")
	for _, tc := range []struct{ value, says string }{
		{testRepository + "=" + testWorkflow + "=" + testRef, "want <repository>=<workflow path>=<ref>=<request token file>"},
		{testRepository + "==" + testRef + "=" + file, "want <repository>=<workflow path>=<ref>=<request token file>"},
		{"example-repo=" + testWorkflow + "=" + testRef + "=" + file, `repository "example-repo" is not <owner>/<name>`},
		{"example-org/example-repo/extra=" + testWorkflow + "=" + testRef + "=" + file, `repository "example-org/example-repo/extra" is not <owner>/<name>`},
		{testRepository + "=example-job.yaml=" + testRef + "=" + file, `workflow path "example-job.yaml" is not a file under .github/workflows/`},
		{testRepository + "=.github/workflows/=" + testRef + "=" + file, `workflow path ".github/workflows/" is not a file under .github/workflows/`},
		{testRepository + "=" + testWorkflow + "=main=" + file, `ref "main" is not refs/<kind>/<name>`},
		{testRepository + "=" + testWorkflow + "=refs/heads/=" + file, `ref "refs/heads/" is not refs/<kind>/<name>`},
	} {
		var stderr lockedBuffer
		code := run(endedContext(), clocktest.New(testStart), []string{"--actions-token", tc.value}, &stderr)
		if code != exitUsageError || !strings.Contains(stderr.String(), tc.says) {
			t.Errorf("--actions-token %s: exit %d, stderr %q; want %d saying %q", tc.value, code, stderr.String(), exitUsageError, tc.says)
		}
	}
}
