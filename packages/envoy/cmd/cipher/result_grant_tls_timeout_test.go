package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/tlstimeout"
	"github.com/sjawhar/envoy/tlstimeout/tlstimeouttest"
)

// R11 of dispatch://INFRA-3562, the result grant's own client: `agent-secrets result-grant -- env`,
// run in this process so that the record its trade's client writes to is the test's, as a GitHub
// job runs it (runResultGrantCommand's environment) but at a broker whose listener takes the
// connection and never answers TLS. The trade ends in net/http's own TLS handshake timeout after
// http.DefaultTransport's 10 s, result-grant exits 1 and the command never runs, and the trade's
// client (cmdResultGrant's own, over tlstimeout.Transport) records it (tlsTimeouts): one line
// naming agent-secrets, the broker's host and port alone and the handshake timeout as its event,
// with neither the run's token the trade carried, nor the bearer of the runner's token request,
// nor the path of the call.
func TestTheResultGrantsTradeRecordsATLSHandshakeTimeout(t *testing.T) {
	// Not parallel: it sets the package variable tlsTimeouts, and environment variables of the whole process (t.Setenv).
	var record logtest.Buffer
	dir := t.TempDir()
	previous := tlsTimeouts
	tlsTimeouts = &tlstimeout.Recorder{
		Client: "agent-secrets", Stderr: &record, Bound: time.Second,
		StampDir: filepath.Join(dir, "stamps"), Curl: filepath.Join(dir, "no-curl"),
	}
	t.Cleanup(func() { tlsTimeouts = previous })
	host := tlstimeouttest.Silent(t)
	runner := runnerTokenEndpoint(t)
	for _, variable := range [][2]string{
		{"PATH", "/usr/bin:/bin"}, {"HOME", t.TempDir()}, {"XDG_RUNTIME_DIR", t.TempDir()},
		{"AGENT_SECRETS_URL", "https://" + host}, {"AGENT_SECRETS_MACHINE_IDENTITY", "github-actions"},
		{"AGENT_SECRETS_MACHINE_AUDIENCE", "example-broker"}, {"ACTIONS_ID_TOKEN_REQUEST_URL", runner.URL},
		{cipherclient.ActionsIDTokenRequestTokenVar, runnerRequestToken}, {"DISPATCH_URL", "https://" + resultHost},
	} {
		t.Setenv(variable[0], variable[1])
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
