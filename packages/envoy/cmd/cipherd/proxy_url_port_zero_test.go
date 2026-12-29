package main

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
)

func TestALocalRunsPortZeroProxyURLIsTheProxysBoundAddress(t *testing.T) {
	t.Parallel()
	e := newResultsEnvironment(t, "BROKER_AIRLOCK_PROXY_URL=http://127.0.0.1:0")
	b := e.start(t)
	status, body := postTokenAt(t, b.Addr, "http://"+b.Addr, askedForThePlaceholder(runForm(mintResultRunToken(t, e.github, e.githubKey, resultsBranch, "1"), "")))
	airlock, _ := body[oauthwire.ExtraProxy].(map[string]any)
	if status != http.StatusOK || airlock == nil {
		t.Fatalf("the run's placeholder exchange = %d %v; want 200 with the airlock's settings", status, body)
	}
	if got, want := airlock["proxy_url"], "http://"+b.proxyAddr; got != want {
		t.Fatalf("the run is handed the proxy's URL %v; want %s, the address the proxy bound", got, want)
	}
}
