package main

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/tlstimeout/tlstimeouttest"

	"github.com/sjawhar/legion/daemon/internal/app/clicmd"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The reads `legion` makes of a daemon's API: `legion state` (get) and `legion claims list`
// (clicmd.Operator.Do), against a LEGION_DAEMON_URL whose https daemon takes the connection and
// never answers TLS, each exit 1 after http.DefaultTransport's 10 s with the refusal the same read
// through http.DefaultClient, which records nothing, names; and before it the record under them
// (clicmd.DaemonClient) writes one line naming legion, the host and port alone and the handshake
// timeout as its event, with neither the operator's bearer nor the route. Each runs in a
// process of its own (legionIn), which reads the daemon's address from its own environment, and is
// handed a stamps directory and a bound of its own (tlsRecordEnv).
func TestLegionsDaemonAPIClientRecordsATLSHandshakeTimeout(t *testing.T) {
	t.Parallel()
	silent := tlstimeouttest.Silent(t)
	base := "https://" + silent
	const bearer = "invented-operator-bearer-not-a-secret"
	tokenFile := writeFile(t, "operator-token", bearer+"\n")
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
			// The same read through http.DefaultClient, beside the command, so the two wait out
			// their 10 s at once.
			bare := make(chan error, 1)
			go func() {
				response, err := http.DefaultClient.Get(base + tc.route)
				if response != nil {
					_ = response.Body.Close()
				}
				bare <- err
			}()
			code, _, stderr := legionIn(t, t.TempDir(), tlsRecordEnv(t, map[string]string{"LEGION_DAEMON_URL": base}), "", tc.args...)
			unrecorded := testwait.Receive(t, "the read through http.DefaultClient", bare)
			if unrecorded == nil {
				t.Fatalf("the read through http.DefaultClient succeeded against a daemon that never answers TLS")
			}
			want := tc.says + redact.RequestError(clicmd.DaemonServer, base+tc.route, unrecorded).Error()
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
