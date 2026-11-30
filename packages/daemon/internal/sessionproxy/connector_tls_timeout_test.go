package sessionproxy

import (
	"context"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"cloud.google.com/go/cloudsqlconn"

	"github.com/sjawhar/envoy/tlstimeout"
	"github.com/sjawhar/envoy/tlstimeout/tlstimeouttest"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// R11 of dispatch://INFRA-3562, the session proxy's writer token: a dial through the real
// connector, whose impersonation needs the federated token, while the security token service takes
// the connection and never answers TLS, fails with net/http's TLS handshake timeout after
// http.DefaultTransport's 10 s, and no generateAccessToken call is sent without the federated
// token; the exchange's record (connectorOptions) writes one line naming legion, the host and port
// alone and the handshake timeout as its event, with neither the writer token the exchange sent
// nor its path. The record's curl starts through the start the proxy was given (startCurl), once.
func TestTheSessionProxysWriterTokenExchangeRecordsATLSHandshakeTimeout(t *testing.T) {
	// Not parallel: it sets environment variables (neverAskThePodsCredentials).
	neverAskThePodsCredentials(t)
	const account = "legion-sessions@example-project.iam.gserviceaccount.com"
	const writerToken = "invented-writer-token-not-a-secret"
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "token")
	writeWriterToken(t, tokenFile, writerToken)
	iam := &iamCredentialsFake{t: t}
	admin := newAdminAPIFake(t)
	host := tlstimeouttest.Silent(t)
	var stderr testlog.Buffer
	curl := filepath.Join(dir, "no-curl")
	var (
		mu      sync.Mutex
		started []string
	)
	start := func(cmd *exec.Cmd) (func(), error) {
		mu.Lock()
		started = append(started, cmd.Path)
		mu.Unlock()
		return procgroup.NoReaper(cmd)
	}
	// The proxy's serving context, which ends every exchange still running once the test is over.
	serving, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	opts, err := connectorOptions(serving, Signer{Account: account, WriterAudience: testWriterAudience, WriterTokenFile: tokenFile}, googleEndpoints{
		iam: handlerTransport{iam}, stsURL: "https://" + host + "/v1/token",
		tlsTimeouts: tlstimeout.Recorder{Stderr: &stderr, Bound: time.Second, StampDir: filepath.Join(dir, "stamps"), Curl: curl},
	}, start)
	if err != nil {
		t.Fatalf("connectorOptions: %v", err)
	}
	dialer, err := cloudsqlconn.NewDialer(context.Background(), append(opts, cloudsqlconn.WithAdminAPIEndpoint(admin.url+"/"))...)
	if err != nil {
		t.Fatalf("NewDialer: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	conn, dialErr := dialer.Dial(ctx, testInstance)
	if conn != nil {
		_ = conn.Close()
	}
	if err := dialer.Close(); err != nil {
		t.Errorf("close the connector: %v", err)
	}
	stop()

	if !tlstimeout.IsTimeout(dialErr) {
		t.Errorf("Dial = %v, want net/http's TLS handshake timeout of the writer token's exchange", dialErr)
	}
	if asked := iam.requests(); len(asked) != 0 {
		t.Errorf("IAM Credentials was sent %d requests, want none: no federated token was ever given to sign one", len(asked))
	}
	written := stderr.String()
	if strings.Count(written, "\n") != 1 || !strings.HasPrefix(written, "legion: tls handshake timeout recorded: host="+host+" event=handshake_timeout ") {
		t.Errorf("the exchange wrote %q, want one record line naming legion, host=%s and event=handshake_timeout", written, host)
	}
	for _, word := range []string{writerToken, "/v1", "token"} {
		if strings.Contains(written, word) {
			t.Errorf("the record holds %q of the exchange: %q", word, written)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(started, []string{curl}) {
		t.Errorf("the proxy's start was asked to start %q, want the record's curl %s once", started, curl)
	}
}

// iamCredentialsHost is the host of the IAM Credentials API, which the impersonation library calls
// at its constant endpoint, https://iamcredentials.googleapis.com, on port 443 (connectorOptions).
const iamCredentialsHost = "iamcredentials.googleapis.com"

// R11 of dispatch://INFRA-3562, the session proxy's IAM Credentials client: with a writer token, a
// dial through the real connector exchanges the token at the security token service, which
// answers here (newSTSFake), and then sends each impersonated source's generateAccessToken call to
// iamcredentials.googleapis.com:443 with the federated token, on the IAM Credentials client
// (connectorOptions). Where that address takes the connection and never answers TLS, the dial
// fails with net/http's TLS handshake timeout, and the client's record writes one line naming
// legion, the request URL's host (the URL names no port) and the handshake timeout as its event,
// with neither the writer token, nor the federated token, nor the call's path. The record's curl
// starts through the start the proxy was given (startCurl), once. Each subtest gives the client
// its base:
//
//   - a base of the test's own (googleEndpoints.iam), whose dial reaches the silent peer for every
//     address and whose handshake times out after a second;
//   - a nil base, a pod's case, which is http.DefaultTransport read at each call
//     (tlstimeout.Transport): the test puts a clone of the default in its place, whose dial reaches
//     the silent peer for iamcredentials.googleapis.com:443 alone and dials every other address,
//     the fakes', as the default does, so the call's handshake times out after the default's 10 s.
//
// Each base has no proxy, so the call reaches the silent peer. The record's Go probe GETs
// https://iamcredentials.googleapis.com/ on a transport of its own, through the proxy the
// package's TestMain names, which closes each connection at once, so it reaches no host on the
// network.
func TestTheSessionProxysIAMCredentialsCallRecordsATLSHandshakeTimeout(t *testing.T) {
	// Not parallel: it sets environment variables (neverAskThePodsCredentials), and its second subtest replaces http.DefaultTransport.
	t.Run("a base of the test's own", func(t *testing.T) {
		iamCallRecordsATLSHandshakeTimeout(t, &http.Transport{DialContext: silentDial(tlstimeouttest.Silent(t)), TLSHandshakeTimeout: time.Second})
	})
	t.Run("a nil base", func(t *testing.T) {
		silent := silentDial(tlstimeouttest.Silent(t))
		original, ok := http.DefaultTransport.(*http.Transport)
		if !ok {
			t.Fatalf("http.DefaultTransport is a %T, not the *http.Transport this test clones", http.DefaultTransport)
		}
		replaced := original.Clone()
		replaced.Proxy = nil
		dial := replaced.DialContext
		replaced.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			if address == iamCredentialsHost+":443" {
				return silent(ctx, network, address)
			}
			return dial(ctx, network, address)
		}
		http.DefaultTransport = replaced
		t.Cleanup(func() { http.DefaultTransport = original })
		iamCallRecordsATLSHandshakeTimeout(t, nil)
	})
}

// silentDial is a dial of host, a peer that never answers TLS (tlstimeouttest.Silent), whatever
// address the transport asks for.
func silentDial(host string) func(ctx context.Context, network, address string) (net.Conn, error) {
	return func(ctx context.Context, network, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, network, host)
	}
}

// iamCallRecordsATLSHandshakeTimeout dials through the real connector with a writer token, whose
// exchange the security token service fake answers and whose IAM Credentials client sends over
// iam (googleEndpoints.iam, nil for a pod's http.DefaultTransport), a base that meets the silent
// peer at iamcredentials.googleapis.com:443, and checks what
// TestTheSessionProxysIAMCredentialsCallRecordsATLSHandshakeTimeout says.
func iamCallRecordsATLSHandshakeTimeout(t *testing.T, iam http.RoundTripper) {
	t.Helper()
	neverAskThePodsCredentials(t)
	const account = "legion-sessions@example-project.iam.gserviceaccount.com"
	const writerToken = "invented-writer-token-not-a-secret"
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "token")
	writeWriterToken(t, tokenFile, writerToken)
	sts := newSTSFake(t, 3600)
	admin := newAdminAPIFake(t)
	var stderr testlog.Buffer
	curl := filepath.Join(dir, "no-curl")
	var (
		mu      sync.Mutex
		started []string
	)
	start := func(cmd *exec.Cmd) (func(), error) {
		mu.Lock()
		started = append(started, cmd.Path)
		mu.Unlock()
		return procgroup.NoReaper(cmd)
	}
	// The proxy's serving context, which ends every exchange still running once the test is over.
	serving, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	opts, err := connectorOptions(serving, Signer{Account: account, WriterAudience: testWriterAudience, WriterTokenFile: tokenFile}, googleEndpoints{
		iam: iam, stsURL: sts.url,
		tlsTimeouts: tlstimeout.Recorder{Stderr: &stderr, Bound: time.Second, StampDir: filepath.Join(dir, "stamps"), Curl: curl},
	}, start)
	if err != nil {
		t.Fatalf("connectorOptions: %v", err)
	}
	dialer, err := cloudsqlconn.NewDialer(context.Background(), append(opts, cloudsqlconn.WithAdminAPIEndpoint(admin.url+"/"))...)
	if err != nil {
		t.Fatalf("NewDialer: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	conn, dialErr := dialer.Dial(ctx, testInstance)
	if conn != nil {
		_ = conn.Close()
	}
	if err := dialer.Close(); err != nil {
		t.Errorf("close the connector: %v", err)
	}
	stop()

	if !tlstimeout.IsTimeout(dialErr) {
		t.Fatalf("Dial = %v, want net/http's TLS handshake timeout of the generateAccessToken call", dialErr)
	}
	// The two impersonated sources send their calls at once, and of the records their two
	// timeouts start at once one alone goes on (tlstimeout.Recorder.RecordContext): the other
	// returns at once, so its call's error can end the dial while the first still probes.
	testwait.Eventually(t, "the IAM Credentials call's record line", func() bool { return strings.Contains(stderr.String(), "\n") })
	if got := sts.exchanged(); !slices.Equal(got, []string{writerToken}) {
		t.Errorf("the security token service was sent the subject tokens %q, want the writer token once", got)
	}
	written := stderr.String()
	if strings.Count(written, "\n") != 1 || !strings.HasPrefix(written, "legion: tls handshake timeout recorded: host="+iamCredentialsHost+" event=handshake_timeout ") {
		t.Errorf("the IAM Credentials call wrote %q, want one record line naming legion, host=%s and event=handshake_timeout", written, iamCredentialsHost)
	}
	for _, word := range []string{writerToken, federatedToken, "/v1"} {
		if strings.Contains(written, word) {
			t.Errorf("the record holds %q of the call: %q", word, written)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(started, []string{curl}) {
		t.Errorf("the proxy's start was asked to start %q, want the record's curl %s once", started, curl)
	}
}
