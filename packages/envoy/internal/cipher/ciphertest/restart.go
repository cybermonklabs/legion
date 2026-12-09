package ciphertest

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/api"
)

// Restart closes the real broker's connections and reconstructs its OAuth provider
// and machine-login handlers over the same held origin and Postgres store.
// Identities and configuration stay fixed. No token or grant is replaced.
func (r *Rig) Restart(t *testing.T) {
	t.Helper()
	file, err := r.server.Listener.(*net.TCPListener).File()
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	r.server.Close()
	listener, err := net.FileListener(file)
	if err != nil {
		t.Fatal(err)
	}
	// Reuse ReplicaWithoutDispatchSignIn's reconstruction, retaining this rig's
	// actual sign-in setting. NewOAuthProvider reloads its signing state from SQL.
	provider := NewOAuthProvider(r.owner, r.Store, r.podIssuer, r.providerOptions...)
	logins := *r.deps.MachineLogin
	logins.OAuth = provider
	deps := r.deps
	deps.OAuth, deps.MachineLogin, deps.DeviceLogin, deps.TokenHooks = provider, &logins, logins.LoginDevice, logins.TokenHooks()
	mux := http.NewServeMux()
	api.Register(mux, deps)
	r.deps = deps
	next := httptest.NewUnstartedServer(mux)
	_ = next.Listener.Close()
	next.Listener = listener
	next.Start()
	r.server = next
	r.owner.Cleanup(next.Close)
	if next.URL != r.URL {
		t.Fatal("broker restart changed its held origin")
	}
}
