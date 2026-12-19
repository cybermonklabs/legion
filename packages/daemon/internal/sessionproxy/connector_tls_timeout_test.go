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
	"github.com/sjawhar/legion/daemon/internal/testsessionproxy"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The session proxy's writer token: a dial through the real connector, whose impersonation needs
// the federated token, while the security token service takes the connection and never answers TLS,
// fails with net/http's TLS handshake timeout after http.DefaultTransport's 10 s, and no
// generateAccessToken call is sent without the federated token; the exchange's record
// (connectorOptions) writes one line naming legion, the host and port alone and the handshake
// timeout as its event, with neither the writer token the exchange sent nor its path. The record's
// curl starts through the start the proxy was given (startCurl), once.
func TestTheSessionProxysWriterTokenExchangeRecordsATLSHandshakeTimeout(t *testing.T) {
	// Not parallel: it sets environment variables (neverAskThePodsCredentials, in dialWithAWriterToken).
	noConnectorGoroutineOutlives(t)
	iam := &testsessionproxy.IAMCredentials{T: t}
	host := tlstimeouttest.Silent(t)
	dial := dialWithAWriterToken(t, handlerTransport{iam}, "https://"+host+"/v1/token")
	if !tlstimeout.IsTimeout(dial.err) {
		t.Errorf("Dial = %v, want net/http's TLS handshake timeout of the writer token's exchange", dial.err)
	}
	if asked := iam.Requests(); len(asked) != 0 {
		t.Errorf("IAM Credentials was sent %d requests, want none: no federated token was ever given to sign one", len(asked))
	}
	dial.checkRecord(t, "the exchange", host, tlsTimeoutWriterToken, "/v1", "token")
}

// iamCredentialsHost is the host of the IAM Credentials API, which the impersonation library calls
// at its constant endpoint, https://iamcredentials.googleapis.com, on port 443 (connectorOptions).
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
func TestTheSessionProxysIAMCredentialsCallRecordsATLSHandshakeTimeout(t *testing.T) {
	// Not parallel: it sets environment variables (neverAskThePodsCredentials), and its second subtest replaces http.DefaultTransport.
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
		// The race detector orders the connector's reads of http.DefaultTransport before the
		// restore only through the lock dials, and the end of the goroutine that read gives no such
		// order. Each such read is the IAM Credentials client's, which then sends its call over
		// replaced; the silent peer never answers TLS, so no connection is kept to reuse, and each
		// call dials iamcredentials.googleapis.com:443 here while its goroutine waits, since only
		// the client's own 30 s bound ends the call's context (writerCallTimeout), neither the
		// dial's nor the proxy's serving context. dialWithAWriterToken returns only once those
		// goroutines have ended.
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

// iamCallRecordsATLSHandshakeTimeout dials with a writer token (dialWithAWriterToken), whose
// exchange the security token service fake answers and whose IAM Credentials client sends over
// iam (googleEndpoints.iam, nil for a pod's http.DefaultTransport), a base that meets the silent
// peer at iamcredentials.googleapis.com:443, and checks what
// TestTheSessionProxysIAMCredentialsCallRecordsATLSHandshakeTimeout says.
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

// tlsTimeoutWriterToken is the writer token of each dial dialWithAWriterToken makes.
const tlsTimeoutWriterToken = "invented-writer-token-not-a-secret"

// writerTokenDial is one dial dialWithAWriterToken made: its error, what the records of its
// clients wrote, and the record's curl and every command the proxy's start was asked to start.
type writerTokenDial struct {
	err    error
	stderr testlog.Buffer
	curl   string

	mu      sync.Mutex
	started []string
}

// dialWithAWriterToken dials testInstance through the real connector with the writer token
// tlsTimeoutWriterToken, whose exchange goes to stsURL and whose IAM Credentials client sends over
// iam (googleEndpoints), and the admin API a fake of the test's own, and closes the connector and
// ends the proxy's serving context once the dial is over. It returns once no goroutine that started
// after NewDialer and whose stack names the connector (connectorGoroutines) still runs: Close stops
// the refreshes but waits for none in flight, a failed refresh schedules the next at once, and the
// IAM Credentials call's own context is not the dial's. A goroutine that net/http started for a
// connection of the clients, whose stack names no frame of the connector, can still run then.
// Each record writes its line on the goroutine of the call that timed out (tlstimeout.Transport),
// so every record line is in the dial's stderr once it returns. The records of both clients write
// to the dial's stderr, each probe has a second, and the record's curl, which names no program,
// starts through the start the proxy was given (startCurl). The pod's own credentials are never
// asked (neverAskThePodsCredentials).
func dialWithAWriterToken(t *testing.T, iam http.RoundTripper, stsURL string) *writerTokenDial {
	t.Helper()
	neverAskThePodsCredentials(t)
	const account = "legion-sessions@example-project.iam.gserviceaccount.com"
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "token")
	writeWriterToken(t, tokenFile, tlsTimeoutWriterToken)
	admin := testsessionproxy.NewAdminAPI(t)
	dialed := &writerTokenDial{curl: filepath.Join(dir, "no-curl")}
	start := func(cmd *exec.Cmd) (func(), error) {
		dialed.mu.Lock()
		dialed.started = append(dialed.started, cmd.Path)
		dialed.mu.Unlock()
		return procgroup.NoReaper(cmd)
	}
	// The proxy's serving context, which ends every exchange still running once the test is over.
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
	dialer, err := cloudsqlconn.NewDialer(context.Background(), append(opts.options(opts.login, false), cloudsqlconn.WithAdminAPIEndpoint(admin.URL+"/"))...)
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

// checkRecord holds what the records of d's clients wrote to one line naming legion, host and the
// handshake timeout as its event, holding none of words, and the proxy's start to one start, of
// the record's curl. what names the call the line is of.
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

// connectorPackage is the import path of the Cloud SQL connector. A goroutine whose stack dump
// names it, in a frame or in its "created by" line, is what this file calls a connector goroutine.
const connectorPackage = "cloud.google.com/go/cloudsqlconn"

// connectorGoroutines returns the stacks of every connector goroutine running now
// (connectorPackage), keyed by its header, the text before " [" (e.g. "goroutine 346").
// runtime.Stack writes each header at traceback level 1 whatever GOTRACEBACK says, so the header is
// the goroutine's id alone. Goroutine ids are never reused, so a snapshot taken earlier excludes
// goroutines already running then.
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

// connectorGoroutinesSince returns the stacks of the Cloud SQL connector goroutines running now
// that were not in before, sorted and joined by "\n\n", or "" when none remain.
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

// noConnectorGoroutineOutlives snapshots the Cloud SQL connector goroutines already running and
// registers a cleanup that fails t if any connector goroutine started since still runs once every
// later cleanup of t has finished. Call it first in a test or subtest so its cleanup runs last.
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
