package fixturegit

import (
	"encoding/pem"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"testing"
)

// HTTPOrigin is a real git http-backend, over TLS, that serves Remote, a bare repository, as
// <Base>/<owner>/<name>: a deployment's git origin (workspace.GitOrigin) as a Go client of the git
// protocol reaches it, with no proxy. CA is the PEM of the certificate its TLS presents, which such
// a client trusts for Base alone. Every request must present the token it takes over Basic auth as
// GitHub's x-access-token, or is refused 401 as GitHub refuses it.
type HTTPOrigin struct {
	// Base is the origin's https base URL, under which <owner>/<name> is Remote.
	Base string
	// CA is the PEM certificate the origin's TLS presents.
	CA []byte
	// Remote is the bare repository the origin serves as <owner>/<name>.
	Remote string

	token     string
	mu        sync.Mutex
	passwords []string
}

// NewHTTPOrigin is an HTTPOrigin serving remote as repository, `<owner>/<name>`, that takes token.
// It runs the git first on the test process's PATH as its http-backend, and stops when the test
// ends.
func NewHTTPOrigin(tb testing.TB, remote, repository, token string) *HTTPOrigin {
	tb.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		tb.Fatalf("the origin runs a real git http-backend: %v", err)
	}
	root := tb.TempDir()
	served := filepath.Join(root, filepath.FromSlash(repository))
	if err := os.MkdirAll(filepath.Dir(served), 0o700); err != nil {
		tb.Fatal(err)
	}
	if err := os.Symlink(remote, served); err != nil {
		tb.Fatal(err)
	}
	o := &HTTPOrigin{Remote: remote, token: token}
	backend := &cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, ok := r.BasicAuth()
		if ok {
			o.mu.Lock()
			o.passwords = append(o.passwords, password)
			o.mu.Unlock()
		}
		if !ok || user != "x-access-token" || password != o.token {
			w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
			http.Error(w, "Invalid username or token.", http.StatusUnauthorized)
			return
		}
		backend.ServeHTTP(w, r)
	}))
	tb.Cleanup(server.Close)
	o.Base = server.URL
	o.CA = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	return o
}

// Presented is every password a request presented, in order.
func (o *HTTPOrigin) Presented() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.passwords)
}
