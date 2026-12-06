package daemon

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/tlstimeout"
	"github.com/sjawhar/envoy/tlstimeout/tlstimeouttest"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Legion's own clients: a GitHub REST call of the daemon, through the REST client its boot puts on
// the rate counter's transport (countingTokens), to a GitHub that takes the connection and never
// answers TLS fails at its transport's handshake bound (http.DefaultTransport's 10 s in production,
// swapTLSTimeouts' shorter one here) with the error the counter's transport with no record gives
// the same call over the same base transport, and the record under it (tlsTimeouts) writes one
// line naming legion, the host and port alone and the handshake timeout as its event, with neither
// the token the call carried nor its path.
func TestTheDaemonsGitHubRESTClientRecordsATLSHandshakeTimeout(t *testing.T) {
	// Not parallel: it sets the package variables tlsTimeouts and tlsHandshakeBound, and the REST client transport of the whole process (githubrest.SetTransport, in countingTokens).
	stderr := swapTLSTimeouts(t)
	host := tlstimeouttest.Silent(t)
	t.Cleanup(func() { githubrest.SetTransport(nil) })
	tokens, _ := countingTokens(config.GitHubApps{}, "https://"+host, quietLogger())
	t.Cleanup(tokens.Close)
	const token = "ghs_invented-installation-token-not-a-secret"
	call := func(client *http.Client) error {
		req, err := http.NewRequest(http.MethodGet, "https://"+host+"/repos/acme/widgets/pulls", nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "token "+token)
		response, err := client.Do(req)
		if response != nil {
			_ = response.Body.Close()
		}
		return err
	}
	// The same call through a counter's transport with no record, over the same base, beside it,
	// so the two wait out their bound at once.
	bare := make(chan error, 1)
	go func() {
		bare <- call(&http.Client{Transport: githubrate.NewCounter().Transport(tlsTimeoutBase())})
	}()
	recorded := call(githubrest.HTTPClient())
	unrecorded := testwait.Receive(t, "the call through a counter's transport with no record", bare)
	if !tlstimeout.IsTimeout(recorded) || unrecorded == nil || recorded.Error() != unrecorded.Error() {
		t.Errorf("the call answered %v, want net/http's TLS handshake timeout, as the call with no record answered: %v", recorded, unrecorded)
	}
	written := stderr.String()
	if strings.Count(written, "\n") != 1 || !strings.HasPrefix(written, "legion: tls handshake timeout recorded: host="+host+" event=handshake_timeout ") {
		t.Errorf("the client wrote %q, want one record line naming legion, host=%s and event=handshake_timeout", written, host)
	}
	for _, word := range []string{token, "Authorization", "/repos", "pulls"} {
		if strings.Contains(written, word) {
			t.Errorf("the record holds %q of the call: %q", word, written)
		}
	}
}

// Legion's own clients: a page read of the daemon (githubrest.GetPages), through the client for
// page reads its boot puts on the rate counter's transport beside the REST client (countingTokens),
// to a GitHub that takes the connection and never answers TLS fails at its transport's handshake
// bound (http.DefaultTransport's 10 s in production, swapTLSTimeouts' shorter one here) with
// net/http's TLS handshake timeout, the error the read's GET gives on the counter's transport with
// no record over the same base, and the record under it (tlsTimeouts) writes one line naming
// legion, the host and port alone and the handshake timeout as its event, with neither the token
// the read carried nor its path. A page read takes no client of its caller's, only the one
// SetTransport set for the whole process, which the recorded read holds; so the GET with no record
// is the request the read sends for its first page (the page's URL, its token and the REST media
// type), on a client of its own, beside the read, so the two wait out their bound at once.
func TestTheDaemonsGitHubPageReadsRecordATLSHandshakeTimeout(t *testing.T) {
	// Not parallel: it sets the package variables tlsTimeouts and tlsHandshakeBound, and the REST client transport of the whole process (githubrest.SetTransport, in countingTokens).
	stderr := swapTLSTimeouts(t)
	host := tlstimeouttest.Silent(t)
	t.Cleanup(func() { githubrest.SetTransport(nil) })
	const token = "ghs_invented-installation-token-not-a-secret"
	github := githubrest.Client{Token: token, API: githubrest.RepositoryAPI("https://"+host, ghrepo.MustParse("acme/widgets"))}
	tokens, _ := countingTokens(config.GitHubApps{}, "https://"+host, quietLogger())
	t.Cleanup(tokens.Close)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	// The read's first GET through a counter's transport with no record, beside it.
	bare := make(chan error, 1)
	go func() {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, github.API+"/pulls?per_page=100", nil)
		if err != nil {
			bare <- err
			return
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/vnd.github+json")
		response, err := (&http.Client{Transport: githubrate.NewCounter().Transport(tlsTimeoutBase())}).Do(req)
		if response != nil {
			_ = response.Body.Close()
		}
		bare <- err
	}()
	_, recorded := githubrest.GetPages[struct{ Number int }](ctx, github, "/pulls")
	unrecorded := testwait.Receive(t, "the page read's GET through a counter's transport with no record", bare)
	if !tlstimeout.IsTimeout(recorded) || unrecorded == nil || recorded.Error() != unrecorded.Error() {
		t.Errorf("the page read answered %v, want net/http's TLS handshake timeout, as the read with no record answered: %v", recorded, unrecorded)
	}
	written := stderr.String()
	if strings.Count(written, "\n") != 1 || !strings.HasPrefix(written, "legion: tls handshake timeout recorded: host="+host+" event=handshake_timeout ") {
		t.Errorf("the page read wrote %q, want one record line naming legion, host=%s and event=handshake_timeout", written, host)
	}
	for _, word := range []string{token, "Authorization", "Bearer", "/repos", "widgets", "pulls", "per_page"} {
		if strings.Contains(written, word) {
			t.Errorf("the record holds %q of the page read: %q", word, written)
		}
	}
}

// The daemon's agent-secrets login: a call of the client newSecretsLogin hands its login
// (secretsBrokerClient) to a broker that takes the connection and never answers TLS fails at its
// transport's handshake bound (http.DefaultTransport's 10 s in production, swapTLSTimeouts'
// shorter one here) with the error the same client gives on the same base transport with no
// record, and the record under it (tlsTimeouts) writes one line naming legion, the host and port
// alone and the handshake timeout as its event, with neither the proof the call carried nor its
// path.
func TestTheDaemonsAgentSecretsLoginClientRecordsATLSHandshakeTimeout(t *testing.T) {
	// Not parallel: it sets the package variables tlsTimeouts and tlsHandshakeBound.
	stderr := swapTLSTimeouts(t)
	recorded := secretsBrokerClient()
	bare := *recorded
	bare.Transport = tlsTimeoutBase()
	checkBrokerCallRecorded(t, stderr, tlstimeouttest.Silent(t), recorded, &bare)
}

// The daemon's Dispatch credential trade: Token on the client daemonBrokerClient makes for the
// daemon's pod identity, against a broker that takes the connection and never answers TLS, fails
// at its transport's handshake bound (http.DefaultTransport's 10 s in production, swapTLSTimeouts'
// shorter one here) with net/http's TLS handshake timeout, and the record under it (tlsTimeouts,
// put there by RecordBrokerTLSTimeouts) writes one line naming legion, the host and port alone and
// the handshake timeout as its event, with none of the subject token, proof, path or form of the
// trade.
func TestTheDaemonsBrokerTradeRecordsATLSHandshakeTimeout(t *testing.T) {
	// Not parallel: it sets the package variables tlsTimeouts and tlsHandshakeBound, and the transport of every client cipherclient makes in the process (cipherclient.SetTransport, through RecordBrokerTLSTimeouts in daemonBrokerClient).
	stderr := swapTLSTimeouts(t)
	t.Cleanup(func() { cipherclient.SetTransport(nil) })
	host := tlstimeouttest.Silent(t)
	cfg := config.Config{Project: "EXAMPLE", DispatchTokenBroker: true}
	client, _, err := daemonBrokerClient(cfg, getenvOf(podIdentity(t, "https://"+host)), quietLogger())
	if err != nil {
		t.Fatalf("daemonBrokerClient: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := client.Token(ctx); !tlstimeout.IsTimeout(err) {
		t.Errorf("client.Token = %v, want net/http's TLS handshake timeout", err)
	}
	written := stderr.String()
	if strings.Count(written, "\n") != 1 || !strings.HasPrefix(written, "legion: tls handshake timeout recorded: host="+host+" event=handshake_timeout ") {
		t.Errorf("the trade wrote %q, want one record line naming legion, host=%s and event=handshake_timeout", written, host)
	}
	for _, word := range []string{daemonSubjectToken, "DPoP", "/v1", "oauth", "subject_token", "grant_type"} {
		if strings.Contains(written, word) {
			t.Errorf("the record holds %q of the trade: %q", word, written)
		}
	}
}

// The daemon's machine-identity exchange: Token on the client daemonBrokerClient makes for a
// github-actions identity first asks the runner's endpoint for its OIDC token through the client
// cipherclient.MachineIdentity handed the identity. Against a host that takes the connection and
// never answers TLS, that exchange fails at its transport's handshake bound (http.DefaultTransport's
// 10 s in production, swapTLSTimeouts' shorter one here) with net/http's TLS handshake timeout, and
// the record under it (tlsTimeouts, put there by RecordBrokerTLSTimeouts before MachineIdentity
// ran) writes one line naming legion, the silent host and port alone and the handshake timeout as
// its event, with neither the request token nor the path of the exchange.
func TestTheDaemonsMachineIdentityExchangeRecordsATLSHandshakeTimeout(t *testing.T) {
	// Not parallel: it sets the package variables tlsTimeouts and tlsHandshakeBound, and the transport of every client cipherclient makes in the process (cipherclient.SetTransport, through RecordBrokerTLSTimeouts in daemonBrokerClient).
	stderr := swapTLSTimeouts(t)
	t.Cleanup(func() { cipherclient.SetTransport(nil) })
	host := tlstimeouttest.Silent(t)
	const (
		requestToken = "invented-actions-request-token-7c2d"
		requestPath  = "/idtoken/run-4711"
		audience     = "https://broker.example.test"
	)
	env := map[string]string{
		cipherclient.BrokerURLVar:                  "https://broker.example.test",
		cipherclient.IdentityVar:                   cipherclient.IdentityGitHubActions,
		cipherclient.ActionsIDTokenRequestURLVar:   "https://" + host + requestPath,
		cipherclient.ActionsIDTokenRequestTokenVar: requestToken,
		cipherclient.MachineAudienceVar:            audience,
	}
	cfg := config.Config{Project: "EXAMPLE", DispatchTokenBroker: true}
	client, _, err := daemonBrokerClient(cfg, getenvOf(env), quietLogger())
	if err != nil {
		t.Fatalf("daemonBrokerClient: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := client.Token(ctx); !tlstimeout.IsTimeout(err) {
		t.Errorf("client.Token = %v, want net/http's TLS handshake timeout from the machine identity's exchange", err)
	}
	written := stderr.String()
	if strings.Count(written, "\n") != 1 || !strings.HasPrefix(written, "legion: tls handshake timeout recorded: host="+host+" event=handshake_timeout ") {
		t.Errorf("the identity exchange wrote %q, want one record line naming legion, host=%s and event=handshake_timeout", written, host)
	}
	for _, word := range []string{requestToken, requestPath, "/idtoken", "run-4711", audience} {
		if strings.Contains(written, word) {
			t.Errorf("the record holds %q of the identity exchange: %q", word, written)
		}
	}
}

// tlsTestHandshakeBound is the handshake bound of the transport the record's tests send over
// (tlsHandshakeBound, tlsTimeoutBase): the silent host never answers, so any bound ends in
// net/http's TLS handshake timeout, and what the tests hold is the record of that timeout and the
// error it hands back, not the 10 s production waits.
const tlsTestHandshakeBound = 200 * time.Millisecond

// swapTLSTimeouts gives the test a tlsTimeouts of its own, restored when it ends: its line goes to
// the buffer it answers, its stamps to a directory of the test's own, it runs no curl and each
// probe has a second. It sets the transport those clients send over to end a handshake at
// tlsTestHandshakeBound, restored when the test ends too.
func swapTLSTimeouts(t *testing.T) *testlog.Buffer {
	t.Helper()
	stderr := &testlog.Buffer{}
	dir := t.TempDir()
	previous, previousBound := tlsTimeouts, tlsHandshakeBound
	tlsTimeouts = &tlstimeout.Recorder{
		Client: "legion", Stderr: stderr, Bound: time.Second,
		StampDir: filepath.Join(dir, "stamps"), Curl: filepath.Join(dir, "no-curl"),
	}
	tlsHandshakeBound = tlsTestHandshakeBound
	t.Cleanup(func() { tlsTimeouts, tlsHandshakeBound = previous, previousBound })
	return stderr
}

// checkBrokerCallRecorded sends one call to host, a broker that takes the connection and never
// answers TLS (tlstimeouttest.Silent), through recorded and, beside it so the two wait out their
// handshake bound at once, through bare, the same client with no record on the same base
// transport, and holds recorded to net/http's TLS handshake timeout, bare's same error, and one
// record line in stderr naming legion, the host and port alone and the handshake timeout, holding
// nothing of the call's proof or path.
func checkBrokerCallRecorded(t *testing.T, stderr *testlog.Buffer, host string, recorded, bare *http.Client) {
	t.Helper()
	const proof = "invented-proof-not-a-secret"
	call := func(client *http.Client) error {
		req, err := http.NewRequest(http.MethodPost, "https://"+host+"/v1/enrollments/pod", strings.NewReader("{}"))
		if err != nil {
			return err
		}
		req.Header.Set("Proof", proof)
		response, err := client.Do(req)
		if response != nil {
			_ = response.Body.Close()
		}
		return err
	}
	unrecorded := make(chan error, 1)
	go func() { unrecorded <- call(bare) }()
	got := call(recorded)
	want := testwait.Receive(t, "the call through the same client with no record", unrecorded)
	if !tlstimeout.IsTimeout(got) || want == nil || got.Error() != want.Error() {
		t.Errorf("the call answered %v, want net/http's TLS handshake timeout, as the client with no record answered: %v", got, want)
	}
	written := stderr.String()
	if strings.Count(written, "\n") != 1 || !strings.HasPrefix(written, "legion: tls handshake timeout recorded: host="+host+" event=handshake_timeout ") {
		t.Errorf("the client wrote %q, want one record line naming legion, host=%s and event=handshake_timeout", written, host)
	}
	for _, word := range []string{proof, "Proof", "/v1", "enrollments"} {
		if strings.Contains(written, word) {
			t.Errorf("the record holds %q of the call: %q", word, written)
		}
	}
}
