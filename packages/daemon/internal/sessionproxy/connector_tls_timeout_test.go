package sessionproxy

import (
	"context"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"runtime"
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

// The session proxy's writer token: a dial through the real connector, whose impersonation needs
// the federated token, while the security token service takes the connection and never answers TLS,
// fails with net/http's TLS handshake timeout after http.DefaultTransport's 10 s, and no
// generateAccessToken call is sent without the federated token; the exchange's record
// (connectorOptions) writes one line naming legion, the host and port alone and the handshake
// timeout as its event, with neither the writer token the exchange sent nor its path. The record's
// curl starts through the start the proxy was given (startCurl), once.
//
//nolint:paralleltest // it sets environment variables (neverAskThePodsCredentials, in dialWithAWriterToken).
func TestTheSessionProxysWriterTokenExchangeRecordsATLSHandshakeTimeout(t *testing.T) {
	noConnectorGoroutineOutlives(t)
	iam := &iamCredentialsFake{t: t}
	host := tlstimeouttest.Silent(t)
	dial := dialWithAWriterToken(t, handlerTransport{iam}, "https://"+host+"/v1/token")
	if !tlstimeout.IsTimeout(dial.err) {
		t.Errorf("Dial = %v, want net/http's TLS handshake timeout of the writer token's exchange", dial.err)
	}
	if asked := iam.requests(); len(asked) != 0 {
		t.Errorf("IAM Credentials was sent %d requests, want none: no federated token was ever given to sign one", len(asked))
	}
	dial.checkRecord(t, "the exchange", host, tlsTimeoutWriterToken, "/v1", "token")
}

const iamCredentialsHost = "iamcredentials.googleapis.com"

// The session proxy's IAM Credentials client: with a writer token, a dial through the real
// connector exchanges the token at the security token service, which answers here (newSTSFake), and
// then sends each impersonated source's generateAccessToken call to
// iamcredentials.googleapis.com:443 with the federated token, on the IAM Credentials client
// (connectorOptions). Where that address takes the connection and never answers TLS, the dial fails
// with net/http's TLS handshake timeout, and the client's record writes one line naming legion, the
// request URL's host (the URL names no port) and the handshake timeout as its event, with neither
// the writer token, nor the federated token, nor the call's path. The record's curl starts through
// the start the proxy was given (startCurl), once. Each subtest gives the client its base:
//
//   - a base of the test's own (googleEndpoints.iam), whose dial reaches the silent peer for every
//     address and whose handshake times out after a second;
//   - a nil base, a pod's case, which is http.DefaultTransport read at each call
//     (tlstimeout.Transport): the test puts a clone of the default in its place, whose dial reaches
//     the silent peer for iamcredentials.googleapis.com:443 alone and dials every other address,
//     the fakes', as the default does, and whose handshake times out after a second too; it puts
//     the default back only once the connector goroutines that read it have ended.
//
// Each base has no proxy, so the call reaches the silent peer. The record's Go probe GETs
// https://iamcredentials.googleapis.com/ on a transport of its own, through the proxy the
// package's TestMain names, which closes each connection at once, so it reaches no host on the
// network.
//
//nolint:paralleltest // it sets environment variables (neverAskThePodsCredentials), and its second subtest replaces http.DefaultTransport.
func TestTheSessionProxysIAMCredentialsCallRecordsATLSHandshakeTimeout(t *testing.T) {
	t.Run("a base of the test's own", func(t *testing.T) {
		noConnectorGoroutineOutlives(t)
		iamCallRecordsATLSHandshakeTimeout(t, &http.Transport{DialContext: tlstimeouttest.SilentDial(tlstimeouttest.Silent(t)), TLSHandshakeTimeout: time.Second})
	})
	t.Run("a nil base", func(t *testing.T) {
		noConnectorGoroutineOutlives(t)
		silent := tlstimeouttest.SilentDial(tlstimeouttest.Silent(t))
		original, ok := http.DefaultTransport.(*http.Transport)
		if !ok {
			t.Fatalf("http.DefaultTransport is a %T, not the *http.Transport this test clones", http.DefaultTransport)
		}
		replaced := original.Clone()
		replaced.Proxy = nil
		replaced.TLSHandshakeTimeout = time.Second
		dial := replaced.DialContext
		var dials sync.RWMutex
		replaced.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			if address == iamCredentialsHost+":443" {
				dials.RLock()
				defer dials.RUnlock()
				return silent(ctx, network, address)
			}
			return dial(ctx, network, address)
		}
		http.DefaultTransport = replaced
		t.Cleanup(func() {
			dials.Lock()
			defer dials.Unlock()
			http.DefaultTransport = original
		})
		iamCallRecordsATLSHandshakeTimeout(t, nil)
	})
}

func iamCallRecordsATLSHandshakeTimeout(t *testing.T, iam http.RoundTripper) {
	t.Helper()
	sts := newSTSFake(t, 3600)
	dial := dialWithAWriterToken(t, iam, sts.url)
	if !tlstimeout.IsTimeout(dial.err) {
		t.Fatalf("Dial = %v, want net/http's TLS handshake timeout of the generateAccessToken call", dial.err)
	}
	if got := sts.exchanged(); !slices.Equal(got, []string{tlsTimeoutWriterToken}) {
		t.Errorf("the security token service was sent the subject tokens %q, want the writer token once", got)
	}
	dial.checkRecord(t, "the IAM Credentials call", iamCredentialsHost, tlsTimeoutWriterToken, federatedToken, "/v1")
}

const tlsTimeoutWriterToken = "invented-writer-token-not-a-secret"

type writerTokenDial struct {
	err    error
	stderr testlog.Buffer
	curl   string

	mu      sync.Mutex
	started []string
}

func dialWithAWriterToken(t *testing.T, iam http.RoundTripper, stsURL string) *writerTokenDial {
	t.Helper()
	neverAskThePodsCredentials(t)
	const account = "legion-sessions@example-project.iam.gserviceaccount.com"
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "token")
	writeWriterToken(t, tokenFile, tlsTimeoutWriterToken)
	admin := newAdminAPIFake(t)
	dialed := &writerTokenDial{curl: filepath.Join(dir, "no-curl")}
	start := func(cmd *exec.Cmd) (func(), error) {
		dialed.mu.Lock()
		dialed.started = append(dialed.started, cmd.Path)
		dialed.mu.Unlock()
		return procgroup.NoReaper(cmd)
	}
	serving, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	opts, err := connectorOptions(serving, Signer{Account: account, WriterAudience: testWriterAudience, WriterTokenFile: tokenFile}, googleEndpoints{
		iam: iam, stsURL: stsURL,
		tlsTimeouts: tlstimeout.Recorder{Stderr: &dialed.stderr, Bound: time.Second, StampDir: filepath.Join(dir, "stamps"), Curl: dialed.curl},
	}, start)
	if err != nil {
		t.Fatalf("connectorOptions: %v", err)
	}
	before := connectorGoroutines()
	dialer, err := cloudsqlconn.NewDialer(context.Background(), append(opts, cloudsqlconn.WithAdminAPIEndpoint(admin.url+"/"))...)
	if err != nil {
		t.Fatalf("NewDialer: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	conn, dialErr := dialer.Dial(ctx, testInstance)
	if conn != nil {
		_ = conn.Close()
	}
	if err := dialer.Close(); err != nil {
		t.Errorf("close the connector: %v", err)
	}
	stop()
	testwait.Until(t, "every goroutine started after NewDialer whose stack names the connector to end", func() (string, bool) {
		running := connectorGoroutinesSince(before)
		return running, running == ""
	})
	dialed.err = dialErr
	return dialed
}

func (d *writerTokenDial) checkRecord(t *testing.T, what, host string, words ...string) {
	t.Helper()
	written := d.stderr.String()
	if strings.Count(written, "\n") != 1 || !strings.HasPrefix(written, "legion: tls handshake timeout recorded: host="+host+" event=handshake_timeout ") {
		t.Errorf("%s wrote %q, want one record line naming legion, host=%s and event=handshake_timeout", what, written, host)
	}
	for _, word := range words {
		if strings.Contains(written, word) {
			t.Errorf("the record holds %q of %s: %q", word, what, written)
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if !slices.Equal(d.started, []string{d.curl}) {
		t.Errorf("the proxy's start was asked to start %q, want the record's curl %s once", d.started, d.curl)
	}
}

const connectorPackage = "cloud.google.com/go/cloudsqlconn"

func connectorGoroutines() map[string]string {
	buf := make([]byte, 1<<20)
	n := runtime.Stack(buf, true)
	for n == len(buf) {
		buf = make([]byte, 2*len(buf))
		n = runtime.Stack(buf, true)
	}
	running := make(map[string]string)
	for stack := range strings.SplitSeq(strings.TrimSpace(string(buf[:n])), "\n\n") {
		if !strings.Contains(stack, connectorPackage) {
			continue
		}
		header, _, _ := strings.Cut(stack, " [")
		running[header] = stack
	}
	return running
}

func connectorGoroutinesSince(before map[string]string) string {
	var running []string
	for header, stack := range connectorGoroutines() {
		if _, existed := before[header]; !existed {
			running = append(running, stack)
		}
	}
	slices.Sort(running)
	return strings.Join(running, "\n\n")
}

func noConnectorGoroutineOutlives(t *testing.T) {
	t.Helper()
	before := connectorGoroutines()
	t.Cleanup(func() {
		t.Helper()
		if running := connectorGoroutinesSince(before); running != "" {
			t.Errorf("connector goroutines still running after the test:\n%s", running)
		}
	})
}
