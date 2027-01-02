package main

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/tlstimeout/tlstimeouttest"

	"github.com/cybermonklabs/legion/packages/daemon/internal/clicmd"
	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

var defaultTransport = http.DefaultTransport.(*http.Transport)

const testTLSHandshakeEnv = "LEGION_CMD_TEST_TLS_HANDSHAKE"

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
		says  string
	}{
		{name: "legion state", args: []string{"state"}, route: "/legion/v1/state", says: "legion state: read "},
		{name: "legion claims list", args: []string{"claims", "list", "--operator-token-file", tokenFile}, route: claimsRoute, says: "legion claims list: GET "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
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
