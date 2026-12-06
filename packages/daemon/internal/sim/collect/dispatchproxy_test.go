package collect

import (
	"context"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

// Exercise the full collection through the credential-free HTTP protocol that
// dispatch proxy serves, not a forwarding echo. The fake proxy supplies the
// fixture's Dispatch identity only after checking what crossed its Unix socket.
func TestACollectionUsesTheDispatchProxyWithoutABearer(t *testing.T) {
	f := newFixture(t, filepath.Join(t.TempDir(), "raw"))
	socket := testtmp.Socket(t, "dispatch.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int64
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" || r.Header.Get("DPoP") != "" || !strings.HasPrefix(r.RequestURI, "/api/") || r.URL.IsAbs() {
			t.Errorf("proxy received method=%s uri=%s auth-present=%t proof-present=%t", r.Method, r.RequestURI, r.Header.Get("Authorization") != "", r.Header.Get("DPoP") != "")
			http.Error(w, "invalid proxy request", http.StatusBadRequest)
			return
		}
		forward := r.Clone(r.Context())
		forward.Header.Set("Authorization", "Bearer "+fixtureDispatchToken)
		f.serveDispatch(t, w, forward)
	})}
	t.Cleanup(func() { _ = server.Close() })
	go func() { _ = server.Serve(listener) }()
	f.cfg.DispatchURL += "/a-server-prefix-the-proxy-already-adds"
	f.cfg.DispatchToken = ""
	f.cfg.DispatchProxySocket = socket
	collected, err := Collect(context.Background(), f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if requests.Load() == 0 || collected.DispatchReads != int(requests.Load()) {
		t.Fatalf("proxy requests=%d collection reads=%d", requests.Load(), collected.DispatchReads)
	}
	w, err := raw.Build(f.cfg.Out, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if w.Issues["ACME-1"] == nil || w.Repositories["acme/repo-1"] == nil || len(w.Repositories["acme/repo-1"].PullRequests) == 0 {
		t.Fatal("proxy collection did not produce the fixture's real window")
	}
	// A configured socket is a boundary, not a preference. The same valid
	// fixture's direct Dispatch route must not receive a fallback request.
	f.cfg.Out = filepath.Join(t.TempDir(), "unavailable")
	f.cfg.DispatchProxySocket = filepath.Join(filepath.Dir(socket), "unavailable.sock")
	if _, err := Collect(context.Background(), f.cfg); err == nil {
		t.Fatal("collection accepted an unavailable configured Dispatch socket")
	}
	if f.dispatch.count() != 0 {
		t.Fatal("an unavailable proxy socket fell back to direct Dispatch HTTP")
	}
}
