//go:build e2e

package daemon

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type brokerDispatchSetup struct {
	root, binary, brokerURL, accountTokenFile string
	listener                                  *rigListener
	ownOrigin                                 bool
	log                                       io.Writer
	extra                                     []string
	lanes                                     []proxyLane
}

type proxyLane struct {
	proxy *recordingProxy
	url   string
}

func newProxyLanes(t *testing.T, count int) []proxyLane {
	t.Helper()
	lanes := make([]proxyLane, count)
	for i := range lanes {
		proxy := newRecordingProxy()
		at := httptest.NewServer(proxy.at(fmt.Sprintf("lane %d", i+1)))
		t.Cleanup(at.Close)
		lanes[i] = proxyLane{proxy: proxy, url: at.URL}
	}
	return lanes
}

func startBrokerDispatch(t *testing.T, setup brokerDispatchSetup) (*scratchDispatch, *recordingProxy, string, string) {
	t.Helper()
	proxy := newRecordingProxy()
	at := httptest.NewServer(proxy.at("proxy"))
	t.Cleanup(at.Close)
	outside := httptest.NewServer(proxy.at("outside"))
	t.Cleanup(outside.Close)
	listener := httptest.NewServer(setup.listener)
	t.Cleanup(listener.Close)
	github := httptest.NewServer(http.HandlerFunc(rigGitHub))
	t.Cleanup(github.Close)
	origins := []string{at.URL}
	for _, lane := range setup.lanes {
		origins = append(origins, lane.url)
	}
	var env []string
	if !setup.ownOrigin {
		env = append(env, "DISPATCH_SERVER_URL="+rigServerURL)
	}
	env = append(env,
		"DISPATCH_AGENT_SECRETS_URL="+setup.brokerURL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="+setup.accountTokenFile,
		"DISPATCH_PROOF_ORIGINS="+strings.Join(origins, ","),
		"ENVOY_URL="+listener.URL,
		"DISPATCH_APP_CLIENT_ID=Iv1.rig",
		"DISPATCH_APP_PEM_B64="+rigAppKey(t),
		"DISPATCH_GITHUB_API_BASE="+github.URL,
	)
	server := startScratchDispatchOn(t, scratchDispatchOptions{
		root: setup.root, binary: setup.binary, log: setup.log, env: append(env, setup.extra...),
	})
	proxy.forward(server.base)
	for _, lane := range setup.lanes {
		lane.proxy.forward(server.base)
	}
	return server, proxy, at.URL, outside.URL
}
