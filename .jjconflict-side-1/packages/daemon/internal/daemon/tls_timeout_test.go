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
// answers TLS fails at its base's handshake timeout (shortHandshakes) with the error the counter's
// transport with no record gives the same call, and the record under it (tlsTimeouts) writes one
// line naming legion, the host and port alone and the handshake timeout as its event, with neither
// the token the call carried nor its path.
//
//nolint:paralleltest // it sets the package variables tlsTimeouts and clientBase, and the REST client transport of the whole process (githubrest.SetTransport, in countingTokens).
func TestTheDaemonsGitHubRESTClientRecordsATLSHandshakeTimeout(t *testing.T) {
	base := shortHandshakes(t)
	var stderr testlog.Buffer
	dir := t.TempDir()
	previous := tlsTimeouts
	tlsTimeouts = &tlstimeout.Recorder{
		Client: "legion", Stderr: &stderr, Bound: time.Second,
		StampDir: filepath.Join(dir, "stamps"), Curl: filepath.Join(dir, "no-curl"),
	}
	t.Cleanup(func() { tlsTimeouts = previous })
	host := tlstimeouttest.Silent(t)
	t.Cleanup(func() { githubrest.SetTransport(nil) })
	tokens, _ := countingTokens(config.GitHubApps{}, "https://"+host, nil, quietLogger())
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
	// The same call through a counter's transport with no record, beside it, so the two wait out
	// their handshake timeouts at once.
	bare := make(chan error, 1)
	go func() {
		bare <- call(&http.Client{Transport: githubrate.NewCounter().Transport("", base)})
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
// to a GitHub that takes the connection and never answers TLS fails at its base's handshake timeout
// (shortHandshakes) with net/http's TLS handshake timeout, the error the same read gives on the
// counter's transport with no record, and the record under it (tlsTimeouts) writes one line naming
// legion, the host and port alone and the handshake timeout as its event, with neither the token
// the read carried nor its path. The two reads run one after the other, a timeout each: a page read
// takes no client of its caller's, only the one SetTransport set for the whole process, so the read
// with no record has that transport to itself while it runs.
//
//nolint:paralleltest // it sets the package variables tlsTimeouts and clientBase, and the REST client transport of the whole process (githubrest.SetTransport, here and in countingTokens).
func TestTheDaemonsGitHubPageReadsRecordATLSHandshakeTimeout(t *testing.T) {
	base := shortHandshakes(t)
	stderr := swapTLSTimeouts(t)
	host := tlstimeouttest.Silent(t)
	t.Cleanup(func() { githubrest.SetTransport(nil) })
	const token = "ghs_invented-installation-token-not-a-secret"
	github := githubrest.Client{Token: token, API: githubrest.RepositoryAPI("https://"+host, ghrepo.MustParse("acme/widgets"))}
	read := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_, err := githubrest.GetPages[struct{ Number int }](ctx, github, "/pulls")
		return err
	}
	// The same read through a counter's transport with no record, first.
	githubrest.SetTransport(githubrate.NewCounter().Transport("", base))
	unrecorded := read()
	tokens, _ := countingTokens(config.GitHubApps{}, "https://"+host, nil, quietLogger())
	t.Cleanup(tokens.Close)
	recorded := read()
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
// base's handshake timeout (shortHandshakes) with the error the same client gives on that base with
// no record, and the record under it (tlsTimeouts) writes one line naming legion, the host and port
// alone and the handshake timeout as its event, with neither the proof the call carried nor its
// path.
//
//nolint:paralleltest // it sets the package variables tlsTimeouts and clientBase.
func TestTheDaemonsAgentSecretsLoginClientRecordsATLSHandshakeTimeout(t *testing.T) {
	base := shortHandshakes(t)
	stderr := swapTLSTimeouts(t)
	recorded := secretsBrokerClient()
	bare := *recorded
	bare.Transport = base
	checkBrokerCallRecorded(t, stderr, tlstimeouttest.Silent(t), recorded, &bare)
}

// The daemon's broker credential trade: Token on the client daemonBrokerClient makes for the
// daemon's pod identity, against a broker that takes the connection and never answers TLS, fails at
// its base's handshake timeout (shortHandshakes) with net/http's TLS handshake timeout, and the
// record under it (tlsTimeouts, put there by RecordBrokerTLSTimeouts) writes one line naming
// legion, the host and port alone and the handshake timeout as its event, with none of the subject
// token, proof, path or form of the trade.
//
//nolint:paralleltest // it sets the package variables tlsTimeouts and clientBase, and the transport of every client cipherclient makes in the process (cipherclient.SetTransport, through RecordBrokerTLSTimeouts in daemonBrokerClient).
func TestTheDaemonsBrokerTradeRecordsATLSHandshakeTimeout(t *testing.T) {
	shortHandshakes(t)
	stderr := swapTLSTimeouts(t)
	t.Cleanup(func() { cipherclient.SetTransport(nil) })
	host := tlstimeouttest.Silent(t)
	cfg := config.Config{Project: "EXAMPLE", DispatchTokenBroker: true}
	client, _, err := daemonBrokerClient(cfg, brokerReason(cfg), getenvOf(podIdentity(t, "https://"+host)), quietLogger())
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
// never answers TLS, that exchange fails at its base's handshake timeout (shortHandshakes) with
// net/http's TLS handshake timeout, and the record under it (tlsTimeouts, put there by
// RecordBrokerTLSTimeouts before MachineIdentity ran) writes one line naming legion, the silent
// host and port alone and the handshake timeout as its event, with neither the request token nor
// the path of the exchange.
//
//nolint:paralleltest // it sets the package variables tlsTimeouts and clientBase, and the transport of every client cipherclient makes in the process (cipherclient.SetTransport, through RecordBrokerTLSTimeouts in daemonBrokerClient).
func TestTheDaemonsMachineIdentityExchangeRecordsATLSHandshakeTimeout(t *testing.T) {
	shortHandshakes(t)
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
	client, _, err := daemonBrokerClient(cfg, brokerReason(cfg), getenvOf(env), quietLogger())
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

// swapTLSTimeouts gives the test a tlsTimeouts of its own, restored when it ends: its line goes to
// the buffer it answers, its stamps to a directory of the test's own, it runs no curl and each
// probe has a second.
func swapTLSTimeouts(t *testing.T) *testlog.Buffer {
	t.Helper()
	stderr := &testlog.Buffer{}
	dir := t.TempDir()
	previous := tlsTimeouts
	tlsTimeouts = &tlstimeout.Recorder{
		Client: "legion", Stderr: stderr, Bound: time.Second,
		StampDir: filepath.Join(dir, "stamps"), Curl: filepath.Join(dir, "no-curl"),
	}
	t.Cleanup(func() { tlsTimeouts = previous })
	return stderr
}

// shortHandshakes puts under the record of Legion's own clients (clientBase) a clone of the
// transport clientBase holds whose TLS handshake times out after a second, restored when the test
// ends, and answers it, the base a test's call with no record sends over. A call to a host that
// never answers TLS then fails in a second with the error net/http's 10 s gives, and the record
// writes the same line. It clones clientBase, not http.DefaultTransport: TestMain puts the default
// under testtransport's guard, which is no *http.Transport, and clientBase holds the transport
// under that guard, read by this package's initializers before TestMain ran.
func shortHandshakes(t *testing.T) http.RoundTripper {
	t.Helper()
	base, ok := clientBase.(*http.Transport)
	if !ok {
		t.Fatalf("clientBase is a %T, want the *http.Transport this package's initializers read from http.DefaultTransport", clientBase)
	}
	short := base.Clone()
	short.TLSHandshakeTimeout = time.Second
	previous := clientBase
	clientBase = short
	t.Cleanup(func() {
		clientBase = previous
		short.CloseIdleConnections()
	})
	return short
}

// checkBrokerCallRecorded sends one call to host, a broker that takes the connection and never
// answers TLS (tlstimeouttest.Silent), through recorded and, beside it so the two wait out their
// handshake timeouts at once, through bare, the same client with no record, and holds recorded to
// net/http's TLS handshake timeout, bare's same error, and one record line in stderr naming legion,
// the host and port alone and the handshake timeout, holding nothing of the call's proof or path.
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
