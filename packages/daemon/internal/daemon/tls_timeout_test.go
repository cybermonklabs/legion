package daemon

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/tlstimeout"
	"github.com/cybermonklabs/legion/packages/envoy/tlstimeout/tlstimeouttest"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubrest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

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

//nolint:paralleltest // it sets the package variables tlsTimeouts and clientBase.
func TestTheDaemonsAgentSecretsLoginClientRecordsATLSHandshakeTimeout(t *testing.T) {
	base := shortHandshakes(t)
	stderr := swapTLSTimeouts(t)
	recorded := secretsBrokerClient()
	bare := *recorded
	bare.Transport = base
	checkBrokerCallRecorded(t, stderr, tlstimeouttest.Silent(t), recorded, &bare)
}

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
