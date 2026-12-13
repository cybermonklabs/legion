//go:build e2e

package daemon

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// brokerDispatchSetup is what a live proof varies when it starts the real Dispatch beside a
// broker: the checkout Dispatch runs in (root), the Dispatch executable (binary, empty for this
// process's own build), the broker Dispatch reads each broker token back at (brokerURL) and the
// file of the account token it presents there, where Dispatch's output goes as well (log), and
// settings of the caller's own, set last (extra). With ownOrigin false, DISPATCH_SERVER_URL is
// rigServerURL, an origin nothing dials, and the clients call the recording proxy; with it true,
// DISPATCH_SERVER_URL is the scratch server's own address, so a client may call the server
// directly with proofs naming that address.
//
// It holds only names of its own, so broker-boot-recovery.sh copies it into a base tree beside
// that tree's own dispatch_broker_live_test.go.
type brokerDispatchSetup struct {
	root, binary, brokerURL, accountTokenFile string
	natsURL                                   string
	ownOrigin                                 bool
	log                                       io.Writer
	extra                                     []string
	// Newer fixture fields must stay out of the helper copied into older proof builds.
	configure func(*scratchDispatchOptions, *recordingProxy, string)
}

// startBrokerDispatch starts the real Dispatch on a database of its own behind the recording
// proxy, reading broker tokens back at setup.brokerURL, and answers it, the proxy, the proxy's
// address that DISPATCH_PROOF_ORIGINS names and a second address of the proxy that no origin
// names. The Envoy listener and GitHub are stand-ins that report no session and no App
// installation (rigListener, rigGitHub); neither takes part in a broker token's check.
func startBrokerDispatch(t *testing.T, setup brokerDispatchSetup) (*scratchDispatch, *recordingProxy, string, string) {
	t.Helper()
	proxy := newRecordingProxy()
	at := httptest.NewServer(proxy.at("proxy"))
	t.Cleanup(at.Close)
	outside := httptest.NewServer(proxy.at("outside"))
	t.Cleanup(outside.Close)
	listener := httptest.NewServer(http.HandlerFunc(rigListener))
	t.Cleanup(listener.Close)
	github := httptest.NewServer(http.HandlerFunc(rigGitHub))
	t.Cleanup(github.Close)
	var env []string
	if !setup.ownOrigin {
		env = append(env, "DISPATCH_SERVER_URL="+rigServerURL)
	}
	env = append(env,
		"DISPATCH_AGENT_SECRETS_URL="+setup.brokerURL,
		// The file holds the token of the account the broker's BROKER_API_ACCOUNTS lists as the
		// caller "dispatch": the account Dispatch presents to the broker.
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="+setup.accountTokenFile,
		"DISPATCH_PROOF_ORIGINS="+at.URL,
		"ENVOY_URL="+listener.URL,
		"DISPATCH_APP_CLIENT_ID=Iv1.rig",
		"DISPATCH_APP_PEM_B64="+rigAppKey(t),
		"DISPATCH_GITHUB_API_BASE="+github.URL,
	)
	settings := scratchDispatchOptions{
		root: setup.root, binary: setup.binary, log: setup.log, natsURL: setup.natsURL, env: append(env, setup.extra...),
	}
	if setup.configure != nil {
		setup.configure(&settings, proxy, at.URL)
	}
	server := startScratchDispatchOn(t, settings)
	proxy.forward(server.base)
	return server, proxy, at.URL, outside.URL
}
