//go:build e2e

// The rig's order of cleanups (cleanupAfterPanes, RIG.md's "The teardown"): a server a proof puts
// in front of the daemon closes only once the runtime has stopped every pane, so a pane's request
// the server holds never holds the teardown.
package daemon

import (
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestTheRigStopsWorkersBeforeItsDaemonProxy runs one real worker behind a proxy in front of the
// daemon that holds the worker's ready request unanswered, and reads, in the proxy's cleanup,
// that the worker has stopped.
func TestTheRigStopsWorkersBeforeItsDaemonProxy(t *testing.T) {
	// Not parallel: startRig restores the process environment for the live proof.
	bodyEnded, stopSampler := time.Time{}, func() {}
	t.Cleanup(func() { stopSampler(); t.Logf("TEARDOWN-TOTAL %s", time.Since(bodyEnded)) })
	defer func() { bodyEnded = time.Now(); stopSampler = startTeardownSampler() }()
	r := startRig(t, rigOptions{script: "scripts/e2e/lib/live-rig.sh", model: rigModelStandin})
	target, err := url.Parse(r.cfg.DaemonURL)
	if err != nil {
		t.Fatal(err)
	}
	reached, release := make(chan struct{}), make(chan struct{})
	var reachedOnce, releaseOnce sync.Once
	var pane *localPane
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
	if server.Listener, err = testnats.ListenLoopback(); err != nil {
		t.Fatal(err)
	}
	server.Start()
	r.cleanupAfterPanes(func() {
		if pane != nil && pane.running() {
			t.Error("the worker is still running when its daemon proxy begins cleanup")
		}
		releaseOnce.Do(func() { close(release) })
		server.Close()
	})
	r.rt.daemonURL = server.URL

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
