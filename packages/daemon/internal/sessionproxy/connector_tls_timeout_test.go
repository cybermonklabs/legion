package sessionproxy

import (
	"context"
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
