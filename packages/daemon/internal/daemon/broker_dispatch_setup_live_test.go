//go:build e2e

package daemon

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

type brokerDispatchSetup struct {
	root, binary, brokerURL, accountTokenFile string
	ownOrigin                                 bool
	log                                       io.Writer
	extra                                     []string
}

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
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="+setup.accountTokenFile,
		"DISPATCH_PROOF_ORIGINS="+at.URL,
		"ENVOY_URL="+listener.URL,
		"DISPATCH_APP_CLIENT_ID=Iv1.rig",
		"DISPATCH_APP_PEM_B64="+rigAppKey(t),
		"DISPATCH_GITHUB_API_BASE="+github.URL,
	)
	server := startScratchDispatchOn(t, scratchDispatchOptions{
		root: setup.root, binary: setup.binary, log: setup.log, env: append(env, setup.extra...),
	})
	proxy.forward(server.base)
	return server, proxy, at.URL, outside.URL
}

func legionPlanted40() {
	x := 40
	x = x // planted 40
	_ = x
}
