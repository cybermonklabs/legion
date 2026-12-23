package main

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/tlstimeout/tlstimeouttest"

	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var defaultTransport = http.DefaultTransport.(*http.Transport)

const testTLSHandshakeEnv = "LEGION_CMD_TEST_TLS_HANDSHAKE"

// The reads `legion` makes of a daemon's API: `legion state` (get) and `legion claims list`
// (operator.do), against a LEGION_DAEMON_URL whose https daemon takes the connection and never
// answers TLS, each exit 1 after http.DefaultTransport's TLS handshake timeout, cut in that process
// from its 10 s to 100 ms (testTLSHandshakeEnv), with the refusal the same read through a client of
// that transport's kind with the same timeout, which records nothing, names; and before it the
// record under them (daemonClient) writes one line naming legion, the host and port alone and the
// handshake timeout as its event, with neither the operator's bearer nor the route. Each runs in a
// process of its own (legionIn), which reads the daemon's address from its own environment, and is
// handed a stamps directory and a bound of its own (tlsRecordEnv).
func TestLegionsDaemonAPIClientRecordsATLSHandshakeTimeout(t *testing.T) {
	t.Parallel()
	silent := tlstimeouttest.Silent(t)
	base := "https://" + silent
	const bearer = "invented-operator-bearer-not-a-secret"
	const handshake = 100 * time.Millisecond
	tokenFile := writeFile(t, "operator-token", bearer+"\n")
	bareTransport := defaultTransport.Clone()
	bareTransport.TLSHandshakeTimeout = handshake
	bareClient := &http.Client{Transport: bareTransport}
	for _, tc := range []struct {
		name  string
		args  []string
		route string
		// says is how the command's line names the read before the transport's error.
		says string
	}{
		{name: "legion state", args: []string{"state"}, route: "/legion/v1/state", says: "legion state: read "},
		{name: "legion claims list", args: []string{"claims", "list", "--operator-token-file", tokenFile}, route: claimsRoute, says: "legion claims list: GET "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// The same read through a client with the same handshake timeout, beside the command.
			bare := make(chan error, 1)
			go func() {
				response, err := bareClient.Get(base + tc.route)
				if response != nil {
					_ = response.Body.Close()
				}
				bare <- err
			}()
			code, _, stderr := legionIn(t, t.TempDir(), tlsRecordEnv(t, map[string]string{"LEGION_DAEMON_URL": base, testTLSHandshakeEnv: handshake.String()}), "", tc.args...)
			unrecorded := testwait.Receive(t, "the read through a client with the same handshake timeout", bare)
			if unrecorded == nil {
				t.Fatalf("the read through a client with the same handshake timeout succeeded against a daemon that never answers TLS")
			}
			want := tc.says + redact.RequestError(daemonServer, base+tc.route, unrecorded).Error()
			lines := slices.DeleteFunc(strings.Split(stderr, "\n"), func(line string) bool { return line == "" })
			if code != 1 || len(lines) != 2 || !strings.HasPrefix(lines[0], "legion: tls handshake timeout recorded: host="+silent+" event=handshake_timeout ") || lines[1] != want {
				t.Fatalf("%s = exit %d, stderr %q; want exit 1, one record line naming legion, host=%s and event=handshake_timeout, then %q", tc.name, code, stderr, silent, want)
			}
			for _, word := range []string{bearer, "Bearer", "/legion", "claims"} {
				if strings.Contains(lines[0], word) {
					t.Errorf("the record holds %q of the read: %q", word, lines[0])
				}
			}
		})
	}
}
