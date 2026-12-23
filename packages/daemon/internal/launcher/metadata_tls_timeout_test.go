package launcher

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/tlstimeout"
	"github.com/sjawhar/envoy/tlstimeout/tlstimeouttest"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

// The launcher's metadata exchange: a token request whose exchange goes to a security token service
// that takes the connection and never answers TLS is answered as any failed exchange is, 500 `token
// exchange failed`, with the failure's one line naming net/http's TLS handshake timeout, after
// the transport's handshake timeout (http.DefaultTransport's 10 s in a pod, shortened here); and
// the exchange's record (newMetadataServer) writes one line
// naming legion, the host and port alone and the handshake timeout as its event, with neither the
// pod's token the exchange sent nor its path. The record's curl starts through the start the
// launcher hands the endpoint, once.
func TestTheLaunchersMetadataExchangeRecordsATLSHandshakeTimeout(t *testing.T) {
	t.Parallel()
	var stderr testlog.Buffer
	dir := t.TempDir()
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
	const subject = "invented-subject-token-not-a-secret"
	tokenFile := filepath.Join(dir, WorkloadIdentityTokenFile)
	writeSubjectToken(t, tokenFile, subject)
	host := tlstimeouttest.Silent(t)
	logged := &lockedBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	server := newMetadataServer(ctx, MetadataConfig{
		WorkloadPool: testWorkloadPool, IdentityProvider: testIdentityProvider, tokenFile: tokenFile,
		tokenURL:            "https://" + host + "/v1/token",
		tlsHandshakeTimeout: 100 * time.Millisecond,
		tlsTimeouts:         tlstimeout.Recorder{Stderr: &stderr, Bound: time.Second, StampDir: filepath.Join(dir, "stamps"), Curl: curl},
	}, start, func(format string, args ...any) { _, _ = fmt.Fprintf(logged, format+"\n", args...) })
	endpoint := httptest.NewServer(server)
	t.Cleanup(endpoint.Close)

	if response, body := getMetadata(t, endpoint.URL, tokenPath, flavor); response.StatusCode != http.StatusInternalServerError || body != "token exchange failed\n" {
		t.Errorf("the token request answered %d %q, want 500 %q", response.StatusCode, redacted(body), "token exchange failed\n")
	}
	if failures := logged.String(); strings.Count(failures, "launcher: metadata: token exchange failed ") != 1 || !strings.Contains(failures, "net/http: TLS handshake timeout") {
		t.Errorf("the endpoint logged %q, want one failed exchange naming net/http's TLS handshake timeout", failures)
	}
	written := stderr.String()
	if strings.Count(written, "\n") != 1 || !strings.HasPrefix(written, "legion: tls handshake timeout recorded: host="+host+" event=handshake_timeout ") {
		t.Errorf("the exchange wrote %q, want one record line naming legion, host=%s and event=handshake_timeout", written, host)
	}
	for _, word := range []string{subject, "/v1", "token"} {
		if strings.Contains(written, word) {
			t.Errorf("the record holds %q of the exchange: %q", word, written)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(started, []string{curl}) {
		t.Errorf("the launcher's start was asked to start %q, want the record's curl %s once", started, curl)
	}
}
