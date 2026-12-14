//go:build e2e

package daemon

import (
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheRigStopsWorkersBeforeItsDaemonProxy(t *testing.T) {
	reached, release := make(chan struct{}), make(chan struct{})
	var reachedOnce, releaseOnce sync.Once
	var pane *localPane
	r := startRig(t, rigOptions{script: "scripts/e2e/live-rig-smoke.sh", model: rigModelStandin})
	proxy := func(upstream string) string {
		t.Helper()
		target, err := url.Parse(upstream)
		if err != nil {
			t.Fatal(err)
		}
		forward := httputil.NewSingleHostReverseProxy(target)
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Method == http.MethodPost && req.URL.Path == "/legion/v1/claims/ready" {
				reachedOnce.Do(func() { close(reached) })
				select {
				case <-release:
				case <-req.Context().Done():
				}
				return
			}
			forward.ServeHTTP(w, req)
		}))
		_ = server.Listener.Close()
		server.Listener, err = testnats.ListenLoopback()
		if err != nil {
			t.Fatal(err)
		}
		server.Start()
		r.cleanupAfterPanes(func() {
			if pane == nil || pane.running() {
				t.Error("the worker is still running when its daemon proxy begins cleanup")
			}
			releaseOnce.Do(func() { close(release) })
			server.Close()
		})
		return server.URL
	}
	r.rt.daemonURL = proxy(r.cfg.DaemonURL)
	issue := r.cfg.Project + "-1"
	token := r.token(issue, claim.RoleImplementer)
	r.seed(rigSeed{issue: issue, phase: phase.Implementing, role: claim.RoleImplementer, task: rigSmokeTask})
	r.boot()
	select {
	case <-reached:
	case <-testwait.Context(t).Done():
		t.Fatal("the worker did not send its ready request through the proxy")
	}
	pane = r.rt.current(token)
	if pane == nil || !pane.running() {
		t.Fatal("the worker was not running while its ready request was held")
	}
}
