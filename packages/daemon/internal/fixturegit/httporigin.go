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

type HTTPOrigin struct {
	Base   string
	CA     []byte
	Remote string

	token     string
	mu        sync.Mutex
	passwords []string
	requests  int
}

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
		o.mu.Lock()
		o.requests++
		if ok {
			o.passwords = append(o.passwords, password)
		}
		o.mu.Unlock()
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

func (o *HTTPOrigin) Presented() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.passwords)
}

// Requests is the number of requests the origin received, with a credential or without.
func (o *HTTPOrigin) Requests() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.requests
}
