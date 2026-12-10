package main

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/tlstimeout/tlstimeouttest"
)

// The result grant's own client: `agent-secrets result-grant -- env`, run in this process so that
// the record its trade's client writes to is the test's, as a GitHub job runs it
// (resultGrantEnviron) but at a broker whose listener takes the connection and never answers TLS.
// The trade ends in net/http's own TLS handshake timeout after 50 ms, the TLSHandshakeTimeout of
// the clone of http.DefaultTransport the test puts in its place, which cmdResultGrant reads as it
// makes the trade's client. result-grant exits 1 and the command never runs, and the trade's client
// (cmdResultGrant's own, over tlstimeout.Transport) records it (tlsTimeouts): one line naming
// agent-secrets, the broker's host and port alone and the handshake timeout as its event, with
// neither the run's token the trade carried, nor the bearer of the runner's token request, nor the
// path of the call.
func TestTheResultGrantsTradeRecordsATLSHandshakeTimeout(t *testing.T) {
	// Not parallel: it sets the package variable tlsTimeouts, environment variables of the whole process (t.Setenv), and http.DefaultTransport.
	record := swapTLSTimeouts(t)
	original, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		t.Fatalf("http.DefaultTransport is a %T, not the *http.Transport this test clones", http.DefaultTransport)
	}
	quick := original.Clone()
	quick.TLSHandshakeTimeout = 50 * time.Millisecond
	http.DefaultTransport = quick
	t.Cleanup(func() {
		http.DefaultTransport = original
		quick.CloseIdleConnections()
	})
	host := tlstimeouttest.Silent(t)
	for _, pair := range resultGrantEnviron(t, "https://"+host) {
		name, value, _ := strings.Cut(pair, "=")
		t.Setenv(name, value)
	}
	var stdout, stderr bytes.Buffer
	exit := cmdResultGrant([]string{"--", "env"}, &stdout, &stderr)
	if exit != 1 || strings.Contains(stdout.String(), "PATH=") {
		t.Errorf("result-grant at a broker that never answers TLS = exit %d, stdout %q, stderr %q; want exit 1 and nothing run", exit, stdout.String(), stderr.String())
	}
	written := record.String()
	if strings.Count(written, "\n") != 1 || !strings.HasPrefix(written, "agent-secrets: tls handshake timeout recorded: host="+host+" event=handshake_timeout ") {
		t.Errorf("the trade wrote %q (result-grant's stderr %q), want one record line naming agent-secrets, host=%s and event=handshake_timeout", written, stderr.String(), host)
	}
	for _, word := range []string{"the-runs-oidc-token", runnerRequestToken, "/v1", "oauth"} {
		if strings.Contains(written, word) {
			t.Errorf("the record holds %q of the trade: %q", word, written)
		}
	}
}
